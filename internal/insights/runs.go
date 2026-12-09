package insights

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nbharathik/slurm-dashboard/internal/model"
)

// RunGroup is the finished runs of one job name on one GPU type.
type RunGroup struct {
	Name, GPUType string
	Jobs, Failed  int
	// CPU and Mem are hour-weighted averages of the judged runs, Util their
	// GPU busy time; -1 when no run has the figure.
	CPU, Mem       float64
	Util, UtilPeak float64
	VRAMPeakMB     int64 // the largest peak, -1 when unknown
	// RAMPeakMB is the largest host memory peak (-1 when unknown), against
	// the largest request RAMReqMB.
	RAMPeakMB, RAMReqMB int64
	OOM                 bool // a run ran out of memory, so a peak above the request is not file cache
	CPUHours, GPUHours  float64
	// IdleCPUHours and IdleGPUHours follow JobIdle; -1 when none is known.
	IdleCPUHours, IdleGPUHours float64
	Latest                     model.HistoryJob
}

// IdleHours is the group's idle CPU- plus GPU-hours, -1 when unknown.
func (g RunGroup) IdleHours() float64 {
	if g.IdleCPUHours < 0 && g.IdleGPUHours < 0 {
		return -1
	}
	return max(g.IdleCPUHours, 0) + max(g.IdleGPUHours, 0)
}

// GroupRuns groups finished jobs by name (without a trailing run number)
// and GPU type, most idle first. GPU use comes from monitoring (past, by
// internal ID) where there is some, else from accounting.
func GroupRuns(jobs []model.HistoryJob, nodes []model.Node, past map[string]model.GPUUse) []RunGroup {
	type acc struct {
		g                                    RunGroup
		cpuH, cpuW, memH, memW, utilH, utilW float64
	}
	groups := map[[2]string]*acc{}
	var order [][2]string
	for _, h := range jobs {
		if h.State.IsActive() || h.State == model.StatePending {
			continue
		}
		typ := ""
		if h.GPUs > 0 {
			typ = HistoryGPUType(h, nodes)
		}
		key := [2]string{BaseName(h.Name), typ}
		a := groups[key]
		if a == nil {
			a = &acc{g: RunGroup{Name: key[0], GPUType: typ, CPU: -1, Mem: -1, Util: -1, UtilPeak: -1, VRAMPeakMB: -1, RAMPeakMB: -1, IdleCPUHours: -1, IdleGPUHours: -1}}
			groups[key] = a
			order = append(order, key)
		}
		g := &a.g
		g.Jobs++
		if h.State.IsFailure() {
			g.Failed++
		}
		g.OOM = g.OOM || RanOutOfMemory(h)
		if h.End.After(g.Latest.End) || g.Latest.ID.Raw == "" {
			g.Latest = h
		}
		hours := h.Elapsed.Hours()
		g.CPUHours += float64(h.AllocCPUs) * hours
		g.GPUHours += h.Eff.GPUHours
		if !Judged(h) {
			continue
		}
		h = WithGPUUse(h, past)
		if CPUJudged(h) {
			a.cpuH += min(h.Eff.CPU, 1) * hours
			a.cpuW += hours
		}
		if h.State == model.StateCompleted && h.Eff.Mem >= 0 {
			a.memH += min(h.Eff.Mem, 1) * hours
			a.memW += hours
		}
		if h.PeakMemMB > 0 {
			g.RAMPeakMB = max(g.RAMPeakMB, h.PeakMemMB)
		}
		g.RAMReqMB = max(g.RAMReqMB, h.AllocMemMB)
		u := HistoryGPUUse(h, past)
		if u.Util >= 0 && h.GPUs > 0 {
			a.utilH += min(u.Util, 1) * h.Eff.GPUHours
			a.utilW += h.Eff.GPUHours
			g.UtilPeak = max(g.UtilPeak, u.UtilPeak, u.Util)
		}
		g.VRAMPeakMB = max(g.VRAMPeakMB, u.MemPeakMB)
		cpu, gpu, ok := JobIdle(h)
		if ok {
			if h.GPUs == 0 {
				g.IdleCPUHours = max(g.IdleCPUHours, 0) + cpu
			}
			if h.GPUs > 0 && h.Eff.GPUUtil >= 0 {
				g.IdleGPUHours = max(g.IdleGPUHours, 0) + gpu
			}
		}
	}
	out := make([]RunGroup, 0, len(order))
	for _, k := range order {
		a := groups[k]
		if a.cpuW > 0 {
			a.g.CPU = a.cpuH / a.cpuW
		}
		if a.memW > 0 {
			a.g.Mem = a.memH / a.memW
		}
		if a.utilW > 0 {
			a.g.Util = a.utilH / a.utilW
		}
		out = append(out, a.g)
	}
	slices.SortStableFunc(out, func(x, y RunGroup) int {
		return cmp.Or(cmp.Compare(y.IdleHours(), x.IdleHours()), cmp.Compare(y.GPUHours, x.GPUHours),
			cmp.Compare(y.CPUHours, x.CPUHours), strings.Compare(x.Name, y.Name))
	})
	return out
}

// TypeUse is GPU time on one GPU type and how much of it sat idle.
type TypeUse struct {
	Type                  string
	Hours, Measured, Idle float64 // Measured: hours with a utilisation figure
}

// GPUTypeUse totals finished GPU jobs by GPU type, most hours first.
func GPUTypeUse(jobs []model.HistoryJob, nodes []model.Node, past map[string]model.GPUUse) []TypeUse {
	by := map[string]*TypeUse{}
	var order []string
	for _, h := range jobs {
		if h.GPUs == 0 || h.State.IsActive() || h.State == model.StatePending {
			continue
		}
		typ := HistoryGPUType(h, nodes)
		t := by[typ]
		if t == nil {
			t = &TypeUse{Type: typ}
			by[typ] = t
			order = append(order, typ)
		}
		t.Hours += h.Eff.GPUHours
		if u := HistoryGPUUse(h, past); u.Util >= 0 {
			t.Measured += h.Eff.GPUHours
			t.Idle += h.Eff.GPUHours * (1 - min(u.Util, 1))
		}
	}
	out := make([]TypeUse, 0, len(order))
	for _, t := range order {
		out = append(out, *by[t])
	}
	slices.SortStableFunc(out, func(a, b TypeUse) int { return cmp.Compare(b.Hours, a.Hours) })
	return out
}
