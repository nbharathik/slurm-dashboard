// Package metrics reads per-job GPU use from a Prometheus that scrapes
// slurm-job-exporter. It only ever asks about job IDs it is given.
package metrics

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/textsafe"
)

// Limits on what one collection asks of the server.
const (
	Batch       = 150              // job IDs per query
	Timeout     = 30 * time.Second // per request
	MaxBody     = 8 << 20          // bytes per response
	UnusedAfter = 3 * time.Minute  // no GPU memory this long into a job: GPU unused
	maxPoints   = 2000             // samples per series in one subquery
)

// Options configure a Client.
type Options struct {
	URL, CAFile           string
	InsecureTLS           bool
	MemMetric, UtilMetric string
	CPUMetric, RAMMetric  string // "" skips CPU and host memory
	JobLabel              string
	Match                 string // extra selector, already validated
	HostLabel, GPULabel   string // default hostname and gpuid
	UtilKind              string // rate (busy seconds counter, default), percent or fraction
	MemUnit               string // bytes (default) or mib
	CPUUnit               string // auto (default), seconds or nanoseconds
	Retention             time.Duration
}

// Client queries one Prometheus server. It is safe for concurrent use;
// requests run one at a time.
type Client struct {
	opt  Options
	http *http.Client
	sem  chan struct{}
	now  func() time.Time
	// The CPU and host memory metrics are dropped for hostRetry after
	// hostTries batches without a single series, so a site without them
	// costs little.
	hostSeen   atomic.Bool
	hostEmpty  atomic.Int32
	hostDropAt atomic.Int64
}

const (
	hostTries = 3
	hostRetry = time.Hour
)

func (c *Client) hostOn() bool {
	if c.opt.CPUMetric == "" || c.opt.RAMMetric == "" {
		return false
	}
	return c.hostSeen.Load() || c.hostEmpty.Load() < hostTries || c.now().Sub(time.Unix(0, c.hostDropAt.Load())) > hostRetry
}

// noteHost records whether a batch found CPU or memory series.
func (c *Client) noteHost(found bool) {
	if found {
		c.hostSeen.Store(true)
		return
	}
	if c.hostEmpty.Add(1) >= hostTries {
		c.hostDropAt.Store(c.now().UnixNano())
	}
}

// New returns a client, or nil when no URL is set.
func New(opt Options) (*Client, error) {
	if opt.URL == "" {
		return nil, nil
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if opt.InsecureTLS {
		tlsCfg.InsecureSkipVerify = true //nolint:gosec // the user's explicit insecure_tls setting
	}
	if opt.CAFile != "" {
		pem, err := os.ReadFile(opt.CAFile)
		if err != nil {
			return nil, fmt.Errorf("ca_file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("ca_file: no PEM certificate found")
		}
		tlsCfg.RootCAs = pool
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsCfg, ForceAttemptHTTP2: true,
		MaxIdleConns: 1, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: Timeout,
	}
	if !strings.HasPrefix(strings.ToLower(opt.URL), "https://") {
		tr.Proxy = nil // a proxy would see the job IDs in clear text
	}
	if opt.Retention <= 0 {
		opt.Retention = 30 * 24 * time.Hour
	}
	opt.HostLabel = cmp.Or(opt.HostLabel, "hostname")
	opt.GPULabel = cmp.Or(opt.GPULabel, "gpuid")
	return &Client{
		opt: opt,
		http: &http.Client{
			Timeout: Timeout, Transport: tr,
			// A redirect could send the job IDs elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sem: make(chan struct{}, 1),
		now: time.Now,
	}, nil
}

// Host is the server's host, for messages.
func (c *Client) Host() string {
	if u, err := url.Parse(c.opt.URL); err == nil {
		return u.Host
	}
	return c.opt.URL
}

// Job is a job to look up: its internal ID, when it ran (End zero while
// running) and whether it holds GPUs.
type Job struct {
	ID         string
	Start, End time.Time
	GPU        bool
}

// series is one (job, host, GPU) sample.
type series struct {
	job, host, gpu string
	v              float64
}

// query runs an instant query at t (zero for now).
func (c *Client) query(ctx context.Context, q string, t time.Time) ([]series, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.sem }()
	form := url.Values{"query": {q}}
	if !t.IsZero() {
		form.Set("time", strconv.FormatInt(t.Unix(), 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.opt.URL+"/api/v1/query", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach monitoring at %s: %w", c.Host(), unwrapURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("monitoring at %s: %w", c.Host(), err)
	}
	if len(body) > MaxBody {
		return nil, fmt.Errorf("monitoring at %s: reply larger than %d MiB", c.Host(), MaxBody>>20)
	}
	return parse(body, resp.StatusCode, c.opt, c.Host())
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// reply is the part of Prometheus' answer sdash reads.
type reply struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

func parse(body []byte, code int, opt Options, host string) ([]series, error) {
	var r reply
	if err := json.Unmarshal(body, &r); err != nil {
		if code != http.StatusOK {
			return nil, fmt.Errorf("monitoring at %s answered %d", host, code)
		}
		return nil, fmt.Errorf("monitoring at %s: not a Prometheus reply", host)
	}
	if r.Status != "success" {
		msg := r.Error
		if msg == "" {
			msg = "status " + strconv.Itoa(code)
		}
		return nil, fmt.Errorf("monitoring query failed: %s", firstLine(msg))
	}
	if r.Data.ResultType != "vector" {
		return nil, fmt.Errorf("monitoring at %s: unexpected %q result", host, r.Data.ResultType)
	}
	out := make([]series, 0, len(r.Data.Result))
	for _, s := range r.Data.Result {
		id := s.Metric[opt.JobLabel]
		str, ok := s.Value[1].(string)
		if !model.IsPlainJobID(id) || !ok {
			continue
		}
		v, err := strconv.ParseFloat(str, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			continue
		}
		out = append(out, series{job: id, host: label(s.Metric[opt.HostLabel]), gpu: label(s.Metric[opt.GPULabel]), v: v})
	}
	return out, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return textsafe.Field(truncate(s, 200))
}

func label(s string) string { return textsafe.Field(truncate(s, 64)) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// selector is the label match for ids, which must be plain job numbers.
func (c *Client) selector(ids []string) string {
	s := c.opt.JobLabel + `=~"` + strings.Join(ids, "|") + `"`
	if c.opt.Match != "" {
		s += "," + c.opt.Match
	}
	return s
}

func (c *Client) byGPU() string {
	return fmt.Sprintf("sum by (%s, %s, %s)", c.opt.JobLabel, c.opt.HostLabel, c.opt.GPULabel)
}

// memQ is GPU memory in bytes per (job, host, GPU).
func (c *Client) memQ(ids []string) string {
	q := fmt.Sprintf("%s (%s{%s})", c.byGPU(), c.opt.MemMetric, c.selector(ids))
	if c.opt.MemUnit == "mib" {
		q += " * 1048576"
	}
	return q
}

// utilQ is the busy fraction per (job, host, GPU) over window.
func (c *Client) utilQ(ids []string, window string) string {
	switch c.opt.UtilKind {
	case "percent":
		return fmt.Sprintf("%s (%s{%s}) / 100", c.byGPU(), c.opt.UtilMetric, c.selector(ids))
	case "fraction":
		return fmt.Sprintf("%s (%s{%s})", c.byGPU(), c.opt.UtilMetric, c.selector(ids))
	}
	return fmt.Sprintf("%s (rate(%s{%s}[%s]))", c.byGPU(), c.opt.UtilMetric, c.selector(ids), window)
}

// over wraps a query in a subquery function over d, with a step that keeps
// the sample count bounded.
func over(fn, q string, d, minStep time.Duration) string {
	step := max(minStep, (d / maxPoints).Truncate(time.Second))
	return fmt.Sprintf("%s((%s)[%ds:%ds])", fn, q, int64(d.Seconds()), int64(step.Seconds()))
}

// maxOf is the largest value per job: the busiest GPU.
func maxOf(s []series) map[string]float64 {
	out := map[string]float64{}
	for _, x := range s {
		out[x.job] = max(out[x.job], x.v)
	}
	return out
}

// meanOf averages per job over its GPUs, each capped at 1.
func meanOf(s []series) map[string]float64 {
	sum, n := map[string]float64{}, map[string]int{}
	for _, x := range s {
		sum[x.job] += min(x.v, 1)
		n[x.job]++
	}
	for k := range sum {
		sum[k] /= float64(n[k])
	}
	return sum
}

// perGPU lists each job's GPUs with their memory and busy share now.
func perGPU(mem, util []series) map[string][]model.GPUSample {
	type key struct{ job, host, gpu string }
	at := map[key]int{}
	out := map[string][]model.GPUSample{}
	get := func(s series) *model.GPUSample {
		k := key{s.job, s.host, s.gpu}
		i, ok := at[k]
		if !ok {
			i = len(out[s.job])
			at[k] = i
			out[s.job] = append(out[s.job], model.GPUSample{Node: s.host, Index: s.gpu, Util: -1, MemMB: -1})
		}
		return &out[s.job][i]
	}
	for _, s := range mem {
		get(s).MemMB = mib(s.v)
	}
	for _, s := range util {
		get(s).Util = min(s.v, 1)
	}
	for _, g := range out {
		slices.SortFunc(g, func(a, b model.GPUSample) int {
			return cmp.Or(strings.Compare(a.Node, b.Node), cmp.Compare(len(a.Index), len(b.Index)), strings.Compare(a.Index, b.Index))
		})
	}
	return out
}

// plain keeps the jobs with a plain numeric ID, without repeats.
func plain(jobs []Job) []Job {
	seen := map[string]bool{}
	out := make([]Job, 0, len(jobs))
	for _, j := range jobs {
		if model.IsPlainJobID(j.ID) && !seen[j.ID] && !j.Start.IsZero() {
			seen[j.ID] = true
			out = append(out, j)
		}
	}
	return out
}

// cpuQ is the busy cores of each job over window.
func (c *Client) cpuQ(ids []string, window string) string {
	q := fmt.Sprintf("sum by (%s) (rate(%s{%s}[%s]))", c.opt.JobLabel, c.opt.CPUMetric, c.selector(ids), window)
	if c.opt.CPUUnit == "nanoseconds" {
		q += " / 1e+09"
	}
	return q
}

// ramQ is the host memory of each job.
func (c *Client) ramQ(ids []string) string {
	return fmt.Sprintf("sum by (%s) (%s{%s})", c.opt.JobLabel, c.opt.RAMMetric, c.selector(ids))
}

// samples are one batch's per-job figures: for running jobs now and peak,
// for finished ones average and peak. GPU memory and host memory are bytes,
// CPU is cores (or core-nanoseconds a second, see cores).
type samples struct {
	mem, memPeak, util, utilPeak map[string]float64
	cpu, cpuPeak, ram, ramPeak   map[string]float64
	memNow, utilNow              []series // per GPU, running jobs only
	autoCPU                      bool     // CPU unit guessed per value (cores)
}

// window is how far back a batch looks and the time it is measured at
// (zero for now).
type window struct {
	span   time.Duration
	at     time.Time
	finish bool // finished jobs: averages, not values now
}

// batch runs the queries for one batch of jobs: GPU ones for the GPU jobs,
// CPU and memory for all while the site has those metrics.
func (c *Client) batch(ctx context.Context, all, gpu []string, w window) (samples, error) {
	s := samples{autoCPU: c.opt.CPUUnit == "" || c.opt.CPUUnit == "auto"}
	var err error
	step, rateWin := 15*time.Second, "2m"
	if w.finish {
		rateWin = "1m"
	}
	q := func(query string) []series {
		if err != nil {
			return nil
		}
		var out []series
		out, err = c.query(ctx, query, w.at)
		return out
	}
	if len(gpu) > 0 {
		if w.finish {
			s.mem = maxOf(q(over("avg_over_time", c.memQ(gpu), w.span, step)))
			s.util = meanOf(q(over("avg_over_time", c.utilQ(gpu, rateWin), w.span, time.Minute)))
		} else {
			s.memNow = q(c.memQ(gpu))
			s.utilNow = q(c.utilQ(gpu, rateWin))
			s.mem, s.util = maxOf(s.memNow), meanOf(s.utilNow)
		}
		s.memPeak = maxOf(q(over("max_over_time", c.memQ(gpu), w.span, step)))
		s.utilPeak = maxOf(q(over("max_over_time", c.utilQ(gpu, rateWin), w.span, 30*time.Second)))
	}
	if c.hostOn() {
		if w.finish {
			s.cpu = maxOf(q(over("avg_over_time", c.cpuQ(all, rateWin), w.span, time.Minute)))
			s.ram = maxOf(q(over("avg_over_time", c.ramQ(all), w.span, step)))
		} else {
			s.cpu = maxOf(q(c.cpuQ(all, rateWin)))
			s.ram = maxOf(q(c.ramQ(all)))
		}
		s.cpuPeak = maxOf(q(over("max_over_time", c.cpuQ(all, rateWin), w.span, 30*time.Second)))
		s.ramPeak = maxOf(q(over("max_over_time", c.ramQ(all), w.span, step)))
		if err == nil {
			c.noteHost(len(s.cpu)+len(s.ram)+len(s.cpuPeak)+len(s.ramPeak) > 0)
		}
	}
	return s, err
}

// Live returns use now and peak so far for running jobs.
func (c *Client) Live(ctx context.Context, jobs []Job) (map[string]model.GPUUse, error) {
	jobs = plain(jobs)
	out := make(map[string]model.GPUUse, len(jobs))
	now := c.now()
	for chunk := range slices.Chunk(jobs, Batch) {
		all, gpu := ids(chunk)
		oldest := now
		for _, j := range chunk {
			oldest = minTime(oldest, j.Start)
		}
		s, err := c.batch(ctx, all, gpu, window{span: min(now.Sub(oldest), c.opt.Retention) + 15*time.Second})
		if err != nil {
			return out, err
		}
		perGPU := perGPU(s.memNow, s.utilNow)
		for _, j := range chunk {
			u := s.combine(j, now.Sub(j.Start), now)
			if j.GPU && !u.Unused {
				u.GPUs = perGPU[j.ID]
			}
			out[j.ID] = u
		}
	}
	return out, nil
}

// Past returns average and peak use of finished jobs. Jobs that ended
// before the retention window are left out.
func (c *Client) Past(ctx context.Context, jobs []Job) (map[string]model.GPUUse, error) {
	now := c.now()
	oldest := now.Add(-c.opt.Retention)
	var todo []Job
	for _, j := range plain(jobs) {
		if !j.End.IsZero() && j.End.After(oldest) {
			j.Start = maxTime(j.Start, oldest)
			todo = append(todo, j)
		}
	}
	slices.SortFunc(todo, func(a, b Job) int { return a.Start.Compare(b.Start) })
	out := make(map[string]model.GPUUse, len(todo))
	var firstErr error
	for chunk := range slices.Chunk(todo, Batch) {
		all, gpu := ids(chunk)
		start, end := chunk[0].Start, chunk[0].End
		for _, j := range chunk {
			start, end = minTime(start, j.Start), maxTime(end, j.End)
		}
		at := minTime(end.Add(15*time.Second), now)
		s, err := c.batch(ctx, all, gpu, window{span: at.Sub(start) + 30*time.Second, at: at, finish: true})
		if err != nil {
			// The other batches still count; a failing one does not block them.
			firstErr = cmp.Or(firstErr, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		for _, j := range chunk {
			out[j.ID] = s.combine(j, j.End.Sub(j.Start), now)
		}
	}
	return out, firstErr
}

func ids(jobs []Job) (all, gpu []string) {
	for _, j := range jobs {
		all = append(all, j.ID)
		if j.GPU {
			gpu = append(gpu, j.ID)
		}
	}
	return all, gpu
}

// cores guesses a CPU rate's unit (cpu_unit = "auto"): cores busy, or
// core-nanoseconds a second from exporters that count in nanoseconds.
func cores(v float64) float64 {
	if v > 1e4 {
		return v / 1e9
	}
	return v
}

// combine builds one job's use from the batch's per-job maps.
func (s samples) combine(j Job, ran time.Duration, now time.Time) model.GPUUse {
	u := model.UnknownGPUUse()
	u.At = now
	id := j.ID
	cpu := func(v float64) float64 {
		if s.autoCPU {
			return cores(v)
		}
		return v
	}
	if v, ok := s.cpu[id]; ok {
		u.Cores = cpu(v)
	}
	if v, ok := s.cpuPeak[id]; ok {
		u.CoresPeak = max(cpu(v), u.Cores)
	}
	if v, ok := s.ram[id]; ok {
		u.RAMMB = mib(v)
	}
	if v, ok := s.ramPeak[id]; ok {
		u.RAMPeakMB = max(mib(v), u.RAMMB)
	}
	if !j.GPU {
		return u
	}
	_, hasMem := s.memPeak[id]
	if m, ok := s.mem[id]; ok {
		u.MemMB = mib(m)
		hasMem = true
	}
	if hasMem {
		u.MemPeakMB = max(mib(s.memPeak[id]), u.MemMB)
	}
	_, hasUtil := s.utilPeak[id]
	if v, ok := s.util[id]; ok {
		u.Util = min(v, 1)
		hasUtil = true
	}
	if hasUtil {
		u.UtilPeak = max(min(s.utilPeak[id], 1), u.Util)
	}
	// Unused needs the job's own series: none at all is a gap, not idleness.
	if (hasMem || hasUtil) && u.MemPeakMB <= 0 && u.UtilPeak <= 0 && ran > UnusedAfter {
		u.Unused, u.Util, u.UtilPeak, u.MemMB, u.MemPeakMB = true, 0, 0, 0, 0
	}
	return u
}

func mib(b float64) int64 { return int64(b / (1 << 20)) }

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
