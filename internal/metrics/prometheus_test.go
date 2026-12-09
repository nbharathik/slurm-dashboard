package metrics

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nbharathik/slurm-dashboard/internal/model"
)

var now = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

// fakeProm answers instant queries with one sample per GPU for each job ID
// in the query: memory in bytes, busy fractions for rate queries; CPU and
// host memory with one sample per job.
type fakeProm struct {
	mu      sync.Mutex
	queries []string
	mem     map[string][]float64 // job -> per-GPU bytes
	util    map[string][]float64 // job -> per-GPU busy fraction
	cpu     map[string][]float64 // job -> busy cores
	ram     map[string][]float64 // job -> bytes
}

var idsInQuery = regexp.MustCompile(`jobid=~"([0-9|]+)"`)

func (p *fakeProm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/query" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	q := r.FormValue("query")
	p.mu.Lock()
	p.queries = append(p.queries, q)
	p.mu.Unlock()
	var src map[string][]float64
	switch {
	case strings.Contains(q, "sm{"):
		src = p.util
	case strings.Contains(q, "mem{"):
		src = p.mem
	case strings.Contains(q, "cpu{"):
		src = p.cpu
	case strings.Contains(q, "ram{"):
		src = p.ram
	}
	var res []string
	if m := idsInQuery.FindStringSubmatch(q); m != nil {
		for _, id := range strings.Split(m[1], "|") {
			for gpu, v := range src[id] {
				res = append(res, fmt.Sprintf(`{"metric":{"jobid":%q,"hostname":"n1","gpuid":"%d"},"value":[1,"%g"]}`, id, gpu, v))
			}
		}
	}
	_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[%s]}}`, strings.Join(res, ","))
}

func client(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New(Options{URL: url, MemMetric: "mem", UtilMetric: "sm", CPUMetric: "cpu", RAMMetric: "ram", JobLabel: "jobid"})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	return c
}

func TestLiveAndPast(t *testing.T) {
	p := &fakeProm{
		mem:  map[string][]float64{"10": {9 << 30, 2 << 30}, "20": {70 << 30}, "30": {0}},
		util: map[string][]float64{"10": {0.5, 0.1}, "20": {1.4}, "30": {0}},
		cpu:  map[string][]float64{"10": {2e9}, "60": {3.5}}, // nanoseconds a second, and cores
		ram:  map[string][]float64{"10": {40 << 30}, "60": {8 << 30}},
	}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c := client(t, srv.URL)

	live, err := c.Live(context.Background(), []Job{
		{ID: "10", Start: now.Add(-time.Hour), GPU: true},
		{ID: "30", Start: now.Add(-time.Hour), GPU: true},     // GPUs seen, no memory after an hour
		{ID: "35", Start: now.Add(-time.Hour), GPU: true},     // no series at all: no data, not unused
		{ID: "40", Start: now.Add(-time.Minute), GPU: true},   // just started
		{ID: "815_4", Start: now.Add(-time.Hour), GPU: true},  // not a job number: never asked about
		{ID: "10", Start: now.Add(-2 * time.Hour), GPU: true}, // asked once
		{ID: "60", Start: now.Add(-time.Hour)},                // CPU only
	})
	if err != nil {
		t.Fatal(err)
	}
	if u := live["10"]; u.MemMB != 9<<10 || u.MemPeakMB != 9<<10 || u.Util != 0.3 || u.Unused {
		t.Errorf("job 10 = %+v: memory of the busiest GPU, utilisation averaged", u)
	}
	if g := live["10"].GPUs; len(g) != 2 || g[0] != (model.GPUSample{Node: "n1", Index: "0", Util: 0.5, MemMB: 9 << 10}) || g[1].Util != 0.1 || g[1].MemMB != 2<<10 {
		t.Errorf("per GPU = %+v", g)
	}
	if u := live["30"]; !u.Unused || u.Util != 0 {
		t.Errorf("job 30 = %+v, want unused", u)
	}
	if u := live["35"]; u.Unused || u.Util != -1 || u.MemPeakMB != -1 {
		t.Errorf("job 35 = %+v: a wrong metric or a gap is not an unused GPU", u)
	}
	if u := live["40"]; u.Unused || u.Util != -1 || u.MemPeakMB != -1 {
		t.Errorf("job 40 = %+v, want unknown while starting", u)
	}
	if _, ok := live["815_4"]; ok || len(live) != 5 {
		t.Errorf("live = %+v", live)
	}
	if u := live["10"]; u.Cores != 2 || u.RAMMB != 40<<10 || u.RAMPeakMB != 40<<10 {
		t.Errorf("job 10 host = %+v: CPU in nanoseconds a second is cores", u)
	}
	if u := live["60"]; u.Cores != 3.5 || u.RAMMB != 8<<10 || u.Unused || u.Util != -1 || !u.HasHost() {
		t.Errorf("CPU job 60 = %+v: never GPU unused", u)
	}

	past, err := c.Past(context.Background(), []Job{
		{ID: "20", Start: now.Add(-5 * time.Hour), End: now.Add(-4 * time.Hour), GPU: true},
		{ID: "50", Start: now.Add(-90 * 24 * time.Hour), End: now.Add(-89 * 24 * time.Hour), GPU: true}, // past retention
	})
	if err != nil {
		t.Fatal(err)
	}
	if u := past["20"]; u.Util != 1 || u.MemPeakMB != 70<<10 {
		t.Errorf("job 20 = %+v: utilisation is capped at 100%%", u)
	}
	if _, ok := past["50"]; ok {
		t.Error("a job older than the retention was asked about")
	}
	for _, q := range p.queries {
		m := idsInQuery.FindStringSubmatch(q)
		if m == nil {
			t.Fatalf("query without a job selector: %s", q)
		}
		for _, id := range strings.Split(m[1], "|") {
			if id != "10" && id != "30" && id != "35" && id != "40" && id != "20" && id != "60" {
				t.Errorf("asked about job %s: %s", id, q)
			}
			if id == "60" && (strings.Contains(q, "sm{") || strings.Contains(q, "mem{")) {
				t.Errorf("a CPU job was asked about GPUs: %s", q)
			}
		}
		if n := subquerySamples(q); n > maxPoints+1 {
			t.Errorf("%d samples per series in %s", n, q)
		}
	}
}

// A site without CPU and memory metrics stops being asked after a few
// empty batches.
func TestHostMetricsDropped(t *testing.T) {
	p := &fakeProm{mem: map[string][]float64{"1": {1 << 30}}, util: map[string][]float64{"1": {0.5}}}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c := client(t, srv.URL)
	jobs := []Job{{ID: "1", Start: now.Add(-time.Hour), GPU: true}}
	count := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		n := 0
		for _, q := range p.queries {
			if strings.Contains(q, "cpu{") || strings.Contains(q, "ram{") {
				n++
			}
		}
		return n
	}
	for range hostTries + 2 {
		if _, err := c.Live(context.Background(), jobs); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 4*hostTries {
		t.Errorf("%d CPU and memory queries, want %d", n, 4*hostTries)
	}
	// Empty batches at start-up (jobs not scraped yet) do not drop them for good.
	c.now = func() time.Time { return now.Add(hostRetry + time.Minute) }
	if _, err := c.Live(context.Background(), jobs); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 4*hostTries+4 {
		t.Errorf("%d CPU and memory queries after %v, want them asked again", n, hostRetry)
	}
}

var subquery = regexp.MustCompile(`\[(\d+)s:(\d+)s\]`)

func subquerySamples(q string) int {
	m := subquery.FindStringSubmatch(q)
	if m == nil {
		return 0
	}
	var win, step int
	_, _ = fmt.Sscan(m[1], &win)
	_, _ = fmt.Sscan(m[2], &step)
	return win / step
}

func TestBadReplies(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"error status": {http.StatusBadRequest, `{"status":"error","error":"parse error at char 3"}`, "parse error"},
		"html page":    {http.StatusBadGateway, `<html>proxy error</html>`, "answered 502"},
		"not json":     {http.StatusOK, `hello`, "not a Prometheus reply"},
		"matrix":       {http.StatusOK, `{"status":"success","data":{"resultType":"matrix","result":[]}}`, "unexpected"},
		"too large":    {http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[` + strings.Repeat(" ", MaxBody) + `]}}`, "larger than"},
		"rate limited": {http.StatusTooManyRequests, `Too Many Requests`, "answered 429"},
		"limit json":   {http.StatusTooManyRequests, `{"status":"error","errorType":"execution","error":"query limit reached"}`, "query limit reached"},
		"empty":        {http.StatusOK, ``, "not a Prometheus reply"},
		"truncated":    {http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"jobid":"1"`, "not a Prometheus reply"},
		"null":         {http.StatusOK, `null`, "status 200"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := client(t, srv.URL).Live(context.Background(), []Job{{ID: "1", Start: now.Add(-time.Hour)}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// Text from the server reaches the terminal, so control sequences go.
func TestRepliesCleaned(t *testing.T) {
	const esc = "\x1b]52;c;aGk=\x07\x1b[2J"
	js := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail {
			_, _ = fmt.Fprintf(w, `{"status":"error","error":%s}`, js("bad"+esc))
			return
		}
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"jobid":"1","hostname":%s,"gpuid":%s},"value":[1,"1"]}]}}`, js("n1"+esc), js("0"+esc))
	}))
	defer srv.Close()
	jobs := []Job{{ID: "1", Start: now.Add(-time.Hour), GPU: true}}
	live, err := client(t, srv.URL).Live(context.Background(), jobs)
	if err != nil || len(live["1"].GPUs) == 0 {
		t.Fatalf("live = %+v, err = %v", live, err)
	}
	for _, g := range live["1"].GPUs {
		if g.Node != "n1" || g.Index != "0" {
			t.Errorf("sample = %q %q", g.Node, g.Index)
		}
	}
	fail = true
	_, err = client(t, srv.URL).Live(context.Background(), jobs)
	if err == nil || !strings.Contains(err.Error(), "bad") || strings.ContainsAny(err.Error(), "\x1b\x07") {
		t.Errorf("err = %q", err)
	}
}

// A redirect could send job IDs elsewhere: it is not followed.
func TestNoRedirects(t *testing.T) {
	other := httptest.NewServer(&fakeProm{})
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/v1/query", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	if _, err := client(t, srv.URL).Live(context.Background(), []Job{{ID: "1", Start: now.Add(-time.Hour)}}); err == nil {
		t.Fatal("a redirect was followed")
	}
}

// Other exporters: gauges in percent, memory in MiB, CPU in nanoseconds
// and their own label names.
func TestSelectorMatch(t *testing.T) {
	c := &Client{opt: Options{JobLabel: "jobid", Match: `cluster="birch"`}}
	if got, want := c.selector([]string{"1", "2"}), `jobid=~"1|2",cluster="birch"`; got != want {
		t.Errorf("selector %q, want %q", got, want)
	}
}

func TestOtherExporters(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		mu.Lock()
		queries = append(queries, q)
		mu.Unlock()
		v := "0"
		switch {
		case strings.Contains(q, "fb{"):
			v = "2147483648"
		case strings.Contains(q, "busy{"):
			v = "0.5"
		case strings.Contains(q, "cpu{"):
			v = "2"
		}
		_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"hpc_job":"1","node":"n9","gpu":"3"},"value":[1,%q]}]}}`, v)
	}))
	defer srv.Close()
	c, err := New(Options{
		URL: srv.URL, MemMetric: "fb", UtilMetric: "busy", CPUMetric: "cpu", RAMMetric: "ram", JobLabel: "hpc_job",
		HostLabel: "node", GPULabel: "gpu", UtilKind: "percent", MemUnit: "mib", CPUUnit: "nanoseconds",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	live, err := c.Live(context.Background(), []Job{{ID: "1", Start: now.Add(-time.Hour), GPU: true}})
	if err != nil {
		t.Fatal(err)
	}
	u := live["1"]
	if u.MemMB != 2048 || u.Util != 0.5 || u.Cores != 2 || len(u.GPUs) != 1 || u.GPUs[0].Node != "n9" || u.GPUs[0].Index != "3" {
		t.Errorf("use = %+v", u)
	}
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(queries, "\n")
	for _, want := range []string{"by (hpc_job, node, gpu)", "* 1048576", "/ 100", "/ 1e+09"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in queries:\n%s", want, all)
		}
	}
	if strings.Contains(all, "rate(busy") {
		t.Errorf("a gauge was read as a counter:\n%s", all)
	}
}

// Job IDs in plain http never go through a proxy; https may use one.
func TestNoProxyForPlainHTTP(t *testing.T) {
	for url, want := range map[string]bool{"http://mon:9090": false, "https://mon:9090": true} {
		c, err := New(Options{URL: url})
		if err != nil {
			t.Fatal(err)
		}
		if got := c.http.Transport.(*http.Transport).Proxy != nil; got != want {
			t.Errorf("%s: proxy %v, want %v", url, got, want)
		}
	}
}

func TestTLS(t *testing.T) {
	srv := httptest.NewTLSServer(&fakeProm{mem: map[string][]float64{"1": {1 << 30}}})
	defer srv.Close()
	jobs := []Job{{ID: "1", Start: now.Add(-time.Hour), GPU: true}}
	if _, err := client(t, srv.URL).Live(context.Background(), jobs); err == nil {
		t.Fatal("a self-signed certificate was accepted without ca_file")
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, block, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{URL: srv.URL, CAFile: ca, MemMetric: "mem", UtilMetric: "sm", JobLabel: "jobid"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Live(context.Background(), jobs); err != nil || got["1"].MemMB != 1024 {
		t.Fatalf("with ca_file: %+v %v", got, err)
	}
	if _, err := New(Options{URL: srv.URL, CAFile: filepath.Join(t.TempDir(), "missing.pem")}); err == nil {
		t.Error("a missing ca_file must be an error")
	}
	if c, _ := New(Options{}); c != nil {
		t.Error("no URL, no client")
	}
	junk := filepath.Join(t.TempDir(), "junk.pem")
	if err := os.WriteFile(junk, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{URL: srv.URL, CAFile: junk}); err == nil || !strings.Contains(err.Error(), "no PEM") {
		t.Errorf("a ca_file without a certificate: %v", err)
	}
	c, err = New(Options{URL: srv.URL, InsecureTLS: true, MemMetric: "mem", UtilMetric: "sm", JobLabel: "jobid"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Live(context.Background(), jobs); err != nil || got["1"].MemMB != 1024 {
		t.Errorf("insecure_tls: %+v %v", got, err)
	}
}

// A server that never answers costs one deadline, not a hang.
func TestTimeout(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client(t, srv.URL).Live(ctx, []Job{{ID: "1", Start: now.Add(-time.Hour), GPU: true}})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
}
