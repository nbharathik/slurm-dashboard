package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/nbharathik/slurm-dashboard/internal/insights"
	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/report"
	"github.com/nbharathik/slurm-dashboard/internal/slurm"
	"github.com/nbharathik/slurm-dashboard/internal/slurm/units"
	"github.com/nbharathik/slurm-dashboard/internal/state"
)

// utilDoc is the JSON of sdash utilisation.
type utilDoc struct {
	report.Header
	Source string `json:"gpu_source"` // monitoring, accounting or none
	// MonitoringFailed: monitoring is set up but gave nothing, so Source
	// is what was used instead.
	MonitoringFailed bool               `json:"monitoring_failed,omitempty"`
	Days             int                `json:"days"`
	Running          []utilJob          `json:"running"`
	Past             []utilGroup        `json:"past"`
	Errors           []string           `json:"errors"`
	byType           []insights.TypeUse // for the text output
}

type utilJob struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	GPUs     int      `json:"gpus"`
	GPUType  string   `json:"gpu_type"`
	Elapsed  int64    `json:"elapsed_s"`
	CPU      *float64 `json:"cpu_busy,omitempty"`
	Mem      *float64 `json:"mem_peak_of_request,omitempty"`
	Util     *float64 `json:"gpu_busy_now,omitempty"`
	UtilPeak *float64 `json:"gpu_busy_peak,omitempty"`
	VRAMPeak *float64 `json:"vram_peak_gib,omitempty"`
	// VRAMAverage: the figure is the job's total split over its GPUs.
	VRAMAverage bool     `json:"vram_is_average,omitempty"`
	VRAMSize    *float64 `json:"vram_gib,omitempty"`
	Notes       []string `json:"notes"`
	Fits        string   `json:"smaller_gpu_fits,omitempty"`
}

// utilGroup is the finished runs of one job name on one GPU type.
type utilGroup struct {
	Name     string   `json:"name"`
	GPUType  string   `json:"gpu_type"`
	Jobs     int      `json:"jobs"`
	GPUHours float64  `json:"gpu_hours"`
	Util     *float64 `json:"gpu_busy_avg,omitempty"`
	UtilPeak *float64 `json:"gpu_busy_peak,omitempty"`
	VRAMPeak *float64 `json:"vram_peak_gib,omitempty"`
	VRAMSize *float64 `json:"vram_gib,omitempty"`
	Wasted   *float64 `json:"idle_gpu_hours,omitempty"`
}

func newUtilisationCmd(a *app) *cobra.Command {
	var (
		asJSON bool
		days   int
	)
	cmd := &cobra.Command{
		Use:     "utilisation",
		Aliases: []string{"util", "utilization"}, //nolint:misspell // the US spelling works too
		Short:   "What your GPU jobs use: GPU busy time and GPU memory, now and in past runs",
		Long: `Show your running jobs' CPU, memory, GPU busy time and GPU memory against
what they hold, and your finished GPU jobs over the last --days days grouped
by job name and GPU type, with the GPU-hours that sat idle.

GPU figures come from [utilisation] monitoring when configured, else from
Slurm accounting where it records gres/gpuutil and gres/gpumem. Only your own
jobs are looked up.`,
		Example: `  sdash utilisation
  sdash util --days 30
  sdash util --json | jq '.past[] | select(.idle_gpu_hours > 10)'`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if days < 1 || days > slurm.MaxHistoryDays {
				return usageError{fmt.Errorf("--days must be between 1 and %d", slurm.MaxHistoryDays)}
			}
			ctx := cmd.Context()
			rt, err := a.slurmRuntime(ctx)
			if err != nil {
				return err
			}
			doc := a.utilisation(ctx, rt, days)
			if asJSON {
				err = writeJSON(cmd.OutOrStdout(), doc)
			} else {
				err = renderUtilisation(cmd.OutOrStdout(), doc, rt.cfg.GPUNames)
			}
			if err != nil {
				return err
			}
			if !rt.store.MyJobs.Has {
				return rt.hardFail()
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&asJSON, "json", false, "print JSON")
	fl.IntVar(&days, "days", 7, "how many days of finished jobs (1-30)")
	return cmd
}

// monitoring asks the configured monitoring about the user's jobs; ok is
// false without monitoring.
func (a *app) monitoring(ctx context.Context, rt *slurmRuntime, running []model.Job, finished []model.HistoryJob, own map[string]string) (state.GPUData, bool, error) {
	g := a.gpuCollector(rt.cfg, rt.store)
	if g == nil {
		rt.fail("monitoring", rt.store.GPUSetupErr)
		return state.GPUData{}, false, rt.store.GPUSetupErr
	}
	data, err := g.Collect(ctx, state.MonitoredRunningOwn(running, rt.store.User, a.clock(), own, nil), state.MonitoredFinished(finished))
	rt.fail("monitoring", err)
	for printed, o := range own { // key live figures by the ID shown
		if u, ok := data.Live[o]; ok {
			data.Live[printed] = u
		}
	}
	return data, true, err
}

// gpuSourceUsed is where the GPU figures came from: monitoring that failed
// with nothing to show falls back to accounting, if the cluster keeps it.
func gpuSourceUsed(backend string, accounting bool, data state.GPUData, err error) (string, bool) {
	if backend != state.GPUFromMonitoring || err == nil || len(data.Live) > 0 || len(data.Past) > 0 {
		return orNone(backend), false
	}
	if accounting {
		return state.GPUFromAccounting, true
	}
	return "none", true
}

// withMonitoring fills finished jobs' GPU utilisation from monitoring.
func (a *app) withMonitoring(ctx context.Context, rt *slurmRuntime, jobs []model.HistoryJob) []model.HistoryJob {
	data, ok, _ := a.monitoring(ctx, rt, nil, jobs, nil)
	if !ok {
		return jobs
	}
	out := make([]model.HistoryJob, len(jobs))
	for i, j := range jobs {
		out[i] = insights.WithGPUUse(j, data.Past)
	}
	return out
}

func (a *app) utilisation(ctx context.Context, rt *slurmRuntime, days int) utilDoc {
	st := rt.store
	rt.loadJobs(ctx, false)
	st.Nodes.Data, _ = rt.sources.Nodes(ctx)
	var ids []string
	for _, j := range st.MyJobs.Data {
		if j.State == model.StateRunning && j.ID.IsPlain() {
			ids = append(ids, j.ID.Raw)
		}
	}
	stats := map[string]model.JobStat{}
	if st.Caps.HasSstat && len(ids) > 0 {
		s, err := rt.sources.MyStats(state.SnapshotPrivate(ctx), ids[:min(len(ids), maxSampled)])
		if rt.fail("sstat", err) {
			stats = s
		}
	}
	if st.Caps.HasSacct {
		var err error
		st.History.Data, err = rt.sources.History(ctx, days)
		st.History.Has = rt.fail("history", err)
	}
	own := rt.arrayOwn(ctx, st.MyJobs.Data)
	running := state.JoinJobsOwn(st.MyJobs.Data, st.Cluster.Data.Jobs, nil, own)
	gpu, _, merr := a.monitoring(ctx, rt, running, st.History.Data.Jobs, own)
	doc := utilDoc{Header: report.NewHeader(st, a.clock()), Days: days, Running: []utilJob{}}
	doc.Source, doc.MonitoringFailed = gpuSourceUsed(st.GPUBackend, st.Site.GPUAccounting(), gpu, merr)
	doc.MonitoringFailed = doc.MonitoringFailed || st.GPUSetupErr != nil
	var fit []string
	if len(ids) > 0 {
		st.Partitions.Data, _ = rt.sources.Partitions(ctx)
		fit = st.FitGPUTypes()
	}
	for _, f := range insights.Footprints(running, st.Nodes.Data, stats, gpu.Live, st.VRAMGiB, fit) {
		doc.Running = append(doc.Running, utilJobOf(f))
	}
	doc.Past = append([]utilGroup{}, utilGroups(st.History.Data.Jobs, st.Nodes.Data, gpu.Past, st.VRAMGiB)...)
	doc.byType = insights.GPUTypeUse(st.History.Data.Jobs, st.Nodes.Data, gpu.Past)
	doc.Errors = rt.errStrings()
	return doc
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func ptr(v float64) *float64 { return &v }

func utilJobOf(f insights.Footprint) utilJob {
	j := f.Job
	u := utilJob{ID: j.ID.Raw, Name: j.Name, GPUs: j.GPUs, GPUType: f.GPUType, Elapsed: int64(j.TimeUsed.Seconds()), Notes: f.Notes(), Fits: f.Fits}
	if u.Notes == nil {
		u.Notes = []string{}
	}
	if f.CPU >= 0 {
		u.CPU = ptr(f.CPU)
	}
	if f.Mem >= 0 {
		u.Mem = ptr(f.Mem)
	}
	if g := f.GPU; j.GPUs > 0 {
		if g.Util >= 0 {
			u.Util = ptr(g.Util)
		}
		if g.UtilPeak >= 0 {
			u.UtilPeak = ptr(g.UtilPeak)
		}
		if peak := max(g.MemPeakMB, g.MemMB); peak >= 0 {
			u.VRAMPeak = ptr(float64(peak) / 1024)
			u.VRAMAverage = g.MemSplit
		}
	}
	if f.VRAMGiB > 0 {
		u.VRAMSize = ptr(f.VRAMGiB)
	}
	return u
}

// utilGroups is the finished GPU jobs grouped by job name and GPU type,
// most idle GPU-hours first.
func utilGroups(jobs []model.HistoryJob, nodes []model.Node, past map[string]model.GPUUse, vram map[string]float64) []utilGroup {
	var out []utilGroup
	for _, g := range insights.GroupRuns(jobs, nodes, past) {
		if g.GPUHours == 0 {
			continue
		}
		u := utilGroup{Name: g.Name, GPUType: g.GPUType, Jobs: g.Jobs, GPUHours: g.GPUHours}
		if g.Util >= 0 {
			u.Util = ptr(g.Util)
		}
		if g.UtilPeak >= 0 {
			u.UtilPeak = ptr(g.UtilPeak)
		}
		if g.IdleGPUHours >= 0 {
			u.Wasted = ptr(g.IdleGPUHours)
		}
		if g.VRAMPeakMB >= 0 {
			u.VRAMPeak = ptr(float64(g.VRAMPeakMB) / 1024)
		}
		if gib, ok := units.VRAMGiB(g.GPUType, vram); ok {
			u.VRAMSize = ptr(gib)
		}
		out = append(out, u)
	}
	slices.SortStableFunc(out, func(x, y utilGroup) int {
		return cmp.Or(cmp.Compare(deref(y.Wasted), deref(x.Wasted)), cmp.Compare(y.GPUHours, x.GPUHours))
	})
	return out
}

func deref(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}

func pct(p *float64) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", 100**p)
}

func gib(peak, size *float64) string {
	if peak == nil {
		return "-"
	}
	s := fmt.Sprintf("%.1f", *peak)
	if size != nil {
		s += fmt.Sprintf("/%.0f", *size)
	}
	return s
}

func renderUtilisation(w io.Writer, doc utilDoc, names map[string]string) error {
	var b strings.Builder
	switch {
	case doc.Source == state.GPUFromMonitoring:
		b.WriteString("GPU use from monitoring\n")
	case doc.Source == state.GPUFromAccounting && doc.MonitoringFailed:
		b.WriteString("GPU use from Slurm accounting: monitoring failed, see the note below\n")
	case doc.Source == state.GPUFromAccounting:
		b.WriteString("GPU use from Slurm accounting (no peaks while running)\n")
	case doc.MonitoringFailed:
		b.WriteString("GPU use unknown: monitoring failed, see the note below\n")
	default:
		b.WriteString("GPU use is not recorded on this cluster: CPU and memory only (see [utilisation] in docs/config.md)\n")
	}
	gpuName := func(t string, n int) string {
		s := "GPU"
		if t != "" {
			s = units.GPUDisplayName(t, names)
		}
		if n > 1 {
			s += fmt.Sprintf(" x%d", n)
		}
		return s
	}

	fmt.Fprintf(&b, "\nRunning now: %d jobs\n", len(doc.Running))
	if len(doc.Running) > 0 {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "  ID\tNAME\tGPU\tTIME\tCPU\tMEM\tGPU NOW/PEAK\tVRAM GiB PEAK/OF\tNOTES")
		for _, j := range doc.Running {
			notes := j.Notes
			if j.Fits != "" {
				notes = append(notes, "fits "+units.GPUDisplayName(j.Fits, names))
			}
			gpu, util := "-", "-"
			if j.GPUs > 0 {
				gpu = gpuName(j.GPUType, j.GPUs)
				util = pct(j.Util)
				if j.UtilPeak != nil {
					util += "/" + pct(j.UtilPeak)
				}
			}
			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", j.ID, truncate(j.Name, 24), gpu,
				units.FormatShort(time.Duration(j.Elapsed)*time.Second), pct(j.CPU), pct(j.Mem), util, gib(j.VRAMPeak, j.VRAMSize), orDash(strings.Join(notes, ", ")))
		}
		_ = tw.Flush()
	}

	fmt.Fprintf(&b, "\nFinished GPU jobs, last %d days, by name and GPU (most idle first)\n", doc.Days)
	if len(doc.Past) == 0 {
		b.WriteString("  none\n")
	} else {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "  NAME\tGPU\tJOBS\tGPU-H\tGPU % AVG/PEAK\tVRAM GiB PEAK/OF\tIDLE GPU-H")
		for _, g := range doc.Past {
			idle := "-"
			if g.Wasted != nil {
				idle = fmt.Sprintf("%.1f", *g.Wasted)
			}
			_, _ = fmt.Fprintf(tw, "  %s\t%s\t%d\t%.1f\t%s\t%s\t%s\n", truncate(g.Name, 24), gpuName(g.GPUType, 1), g.Jobs, g.GPUHours, pct(g.Util)+"/"+pct(g.UtilPeak), gib(g.VRAMPeak, g.VRAMSize), idle)
		}
		_ = tw.Flush()
		b.WriteString("\nBy GPU type\n")
		for _, t := range doc.byType {
			fmt.Fprintf(&b, "  %-14s %8.1f GPU-h", gpuName(t.Type, 1), t.Hours)
			if t.Measured > 0 {
				fmt.Fprintf(&b, "  idle %.1f GPU-h (%s of measured)", t.Idle, insights.Percent(t.Idle, t.Measured))
			}
			b.WriteString("\n")
		}
	}
	for _, e := range doc.Errors {
		fmt.Fprintf(&b, "\nnote: %s\n", e)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
