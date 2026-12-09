package views

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nbharathik/slurm-dashboard/internal/insights"
	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/slurm/units"
	"github.com/nbharathik/slurm-dashboard/internal/state"
	"github.com/nbharathik/slurm-dashboard/internal/ui/components"
)

// maxCardGPUs is how many GPUs the card draws one by one.
const maxCardGPUs = 8

// ownKey is the job number monitoring and sampling know j by: an array
// task's own number when the lookup has it, else the printed ID.
func ownKey(st *state.Store, j model.Job) string {
	if o, ok := st.ArrayOwn.Data[j.ID.Raw]; ok {
		return o
	}
	return j.ID.Raw
}

// gpuUseFor is a running job's GPU use and where it comes from: monitoring
// first, then the card's sstat sample, then the background one.
func gpuUseFor(ctx *Context, j model.Job, stat *model.JobStat) (model.GPUUse, string, bool) {
	st := ctx.Store
	key := ownKey(st, j)
	if g, ok := st.GPU.Data.LiveUse(key, ctx.Now); ok && st.GPUBackend == state.GPUFromMonitoring {
		return g, "monitoring", true
	}
	if stat == nil {
		if s, ok := st.MyStats.Data[key]; ok {
			stat = &s
		}
	}
	if stat != nil && (stat.HasGPUUtil || stat.GPUMemMB > 0) {
		return insights.AccountedGPUUse(j, *stat), "Slurm accounting", true
	}
	return model.GPUUse{}, "", false
}

// gpuRows are the job card's GPU lines: busy time and memory as bars, each
// GPU, and a smaller GPU that would do.
func gpuRows(ctx *Context, j model.Job, stat *model.JobStat, inner int, row func(label, value string)) {
	th := ctx.Theme
	st := ctx.Store
	typ := insights.GPUTypeOf(j, st.Nodes.Data)
	head := gpuCount(j)
	if typ != "" && j.GPUType == "" {
		head = fmt.Sprintf("%d× %s", j.GPUs, units.GPUDisplayName(typ, ctx.Config.GPUNames))
	}
	if n := j.ID.Tasks(); n > 1 {
		head += fmt.Sprintf(" per task, %d tasks", n)
	}
	g, from, ok := gpuUseFor(ctx, j, stat)
	if !ok || j.State != model.StateRunning {
		hint := "  GPU use is not recorded here; g samples nvidia-smi"
		switch {
		case st.GPUSetupErr != nil:
			hint = "  monitoring not used: " + firstLine(st.GPUSetupErr.Error()) + "; g samples nvidia-smi"
		case st.GPUBackend == state.GPUFromMonitoring && st.GPU.Err != nil:
			hint = "  monitoring: " + firstLine(st.GPU.Err.Error()) + "; g samples nvidia-smi"
		case st.GPUBackend != "" && !j.ID.IsPlain() && (st.GPUBackend != state.GPUFromMonitoring || ownKey(st, j) == j.ID.Raw):
			hint = "  array tasks get GPU figures once finished; g samples nvidia-smi"
		case st.GPUBackend != "":
			hint = "  no recent sample yet; g samples nvidia-smi"
		}
		if j.State == model.StateRunning {
			head += th.Muted.Render(hint)
		}
		row("GPU", head)
		return
	}
	age := ""
	if !g.At.IsZero() {
		age = ", " + units.FormatShort(max(ctx.Now.Sub(g.At), 0)) + " ago"
	}
	row("GPU", head+th.Muted.Render("  "+from+age))
	if st.GPUSetupErr != nil {
		row("", th.Warn.Render("monitoring not used: "+firstLine(st.GPUSetupErr.Error())))
	}
	barW := gaugeWidth(inner) / 2
	mig := units.IsMIG(typ)
	switch {
	case g.Unused:
		row("busy", components.UseBar(th, 0, -1, barW, th.Crit)+" "+th.Crit.Render("not used after "+units.FormatShort(j.TimeUsed)+": is it running on the CPU?"))
	case mig:
		row("busy", th.Muted.Render("not reported for MIG slices"))
	case g.Util >= 0:
		text := components.Percent(th, g.Util) + " now"
		if g.UtilPeak >= 0 {
			text += ", " + components.Percent(th, g.UtilPeak) + " peak"
		}
		row("busy", components.UseBar(th, g.Util, g.UtilPeak, barW, th.EffLevel(g.Util))+" "+text)
	}
	gib, sized := units.VRAMGiB(typ, st.VRAMGiB)
	if peak := max(g.MemPeakMB, g.MemMB); peak >= 0 && !g.Unused {
		text := fmt.Sprintf("%.1f", float64(peak)/1024)
		if sized {
			text += fmt.Sprintf(" of %.0f GiB", gib)
		} else {
			text += " GiB"
		}
		if g.MemPeakMB >= 0 {
			text += " peak"
		}
		switch {
		case g.MemSplit:
			text += th.Muted.Render(", average per GPU")
		case j.GPUs > 1 && len(g.GPUs) <= 1:
			text += th.Muted.Render(", busiest GPU")
		}
		bar := ""
		if sized {
			now := float64(max(g.MemMB, 0)) / 1024 / gib
			style := th.Info
			if float64(peak)/1024/gib > 0.9 {
				style = th.Warn
			}
			bar = components.UseBar(th, now, float64(peak)/1024/gib, barW, style) + " "
		}
		row("VRAM", bar+text)
	}
	if len(g.GPUs) > 1 || (len(g.GPUs) == 1 && j.GPUs > 1) {
		row("each", eachGPU(ctx, j, g.GPUs))
	}
	if g.MemSplit {
		return
	}
	if fit := insights.SmallerGPU(g.MemPeakMB, gib, st.FitGPUTypes(), st.VRAMGiB); fit != "" && j.TimeUsed >= insights.IdleAfter {
		row("fits", th.Info.Render(units.GPUDisplayName(fit, ctx.Config.GPUNames)+" holds this peak; may start sooner"))
	}
}

// eachGPU is one small bar per GPU with its memory, then the GPUs doing
// nothing and those that do not report.
func eachGPU(ctx *Context, j model.Job, gpus []model.GPUSample) string {
	th := ctx.Theme
	nodes := map[string]bool{}
	for _, s := range gpus {
		nodes[s.Node] = true
	}
	var parts, idle []string
	for i, s := range gpus {
		name := s.Index
		if len(nodes) > 1 {
			name = s.Node + "/" + s.Index
		}
		if s.Util >= 0 && s.Util <= 0.01 && s.MemMB >= 0 && s.MemMB <= 100 {
			idle = append(idle, name)
		}
		if i >= maxCardGPUs {
			continue
		}
		mem := ""
		if s.MemMB >= 0 {
			mem = th.Muted.Render(strconv.Itoa(int(float64(s.MemMB)/1024+0.5)) + "G")
		}
		bar := th.Muted.Render("-  ")
		if s.Util >= 0 {
			bar = components.UseBar(th, s.Util, -1, 3, th.EffLevel(s.Util))
		}
		parts = append(parts, th.Muted.Render(name)+" "+bar+" "+mem)
	}
	if extra := len(gpus) - maxCardGPUs; extra > 0 {
		parts = append(parts, th.Muted.Render(fmt.Sprintf("+%d", extra)))
	}
	line := strings.Join(parts, "  ")
	switch {
	case len(idle) == 1:
		line += "  " + th.Warn.Render("GPU "+idle[0]+" not used")
	case len(idle) > 1:
		line += "  " + th.Warn.Render("GPUs "+strings.Join(idle, ", ")+" not used")
	}
	if total := j.GPUs * max(j.ID.Tasks(), 1); len(gpus) < total {
		line += "  " + th.Muted.Render(fmt.Sprintf("%d of %d GPUs report", len(gpus), total))
	}
	return line
}

// hostCPULine is busy cores now as a bar shaded to the peak, then now,
// peak and the average so far (from sstat, when sampled).
func hostCPULine(ctx *Context, j model.Job, h model.GPUUse, avg float64, inner int) string {
	th := ctx.Theme
	n := float64(j.CPUs)
	style := th.EffLevel(h.Cores / n)
	if j.GPUs > 0 {
		style = th.Faint
	}
	text := fmt.Sprintf("%.1f now", h.Cores)
	if h.CoresPeak >= 0 {
		text += fmt.Sprintf(", %.1f peak", h.CoresPeak)
	}
	text += fmt.Sprintf(" of %d cores", j.CPUs)
	if avg >= 0 {
		text += fmt.Sprintf("; %.1f avg (%s)", avg, components.Percent(th, avg/n))
	}
	return components.UseBar(th, h.Cores/n, h.CoresPeak/n, gaugeWidth(inner)/2, style) + " " + text
}

// hostMemLine is host memory now as a bar shaded to the peak, against the
// request. A running job above it may be file cache or close to an OOM kill.
func hostMemLine(ctx *Context, h model.GPUUse, reqMB int64, inner int) string {
	th := ctx.Theme
	req := float64(reqMB)
	text := units.FormatMB(float64(h.RAMMB)) + " now"
	if h.RAMPeakMB >= 0 {
		text += ", " + units.FormatMB(float64(h.RAMPeakMB)) + " peak"
	}
	text += " of " + units.FormatMB(req)
	style := th.Level(float64(h.RAMPeakMB) / req)
	if h.RAMPeakMB > reqMB {
		text += th.Muted.Render("; includes file cache, but near the limit the job can be killed")
	}
	return components.UseBar(th, float64(h.RAMMB)/req, float64(h.RAMPeakMB)/req, gaugeWidth(inner)/2, style) + " " + text
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

// pendingGPULine advises a pending GPU job from earlier runs of its name,
// or returns "".
func pendingGPULine(ctx *Context, j model.Job) string {
	if j.GPUs == 0 {
		return ""
	}
	st := ctx.Store
	r, ok := insights.PastGPURuns(j.Name, st.History.Data.Jobs, st.GPU.Data.Past)
	if !ok || r.PeakMB < 0 {
		return ""
	}
	typ := insights.GPUTypeOf(j, st.Nodes.Data)
	if typ == "" {
		typ = r.GPUType
	}
	line := fmt.Sprintf("Earlier runs: %s peaked at %.1f GiB GPU memory", plural(r.Runs, "run"), float64(r.PeakMB)/1024)
	if r.Split {
		line = fmt.Sprintf("Earlier runs: %s used up to %.1f GiB GPU memory per GPU on average", plural(r.Runs, "run"), float64(r.PeakMB)/1024)
	}
	if r.Util >= 0 {
		line += fmt.Sprintf(", %d%% busy", int(r.Util*100+0.5))
	}
	have, _ := units.VRAMGiB(typ, st.VRAMGiB)
	if r.Split {
		return line
	}
	if fit := insights.SmallerGPU(r.PeakMB, have, st.FitGPUTypes(), st.VRAMGiB); fit != "" {
		line += "; a " + units.GPUDisplayName(fit, ctx.Config.GPUNames) + " would do and may start sooner"
	}
	return line
}
