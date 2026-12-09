package insights

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/slurm/units"
)

// GPU footprint thresholds.
const (
	GPUIdleNote   = 0.2  // "idle N%" from this much idle time
	VRAMFreeNote  = 0.5  // "VRAM N% free" from this much never used
	BigGPUGiB     = 75.0 // a GPU this large is worth right-sizing (H100 reports 79.6)
	OversizedVRAM = 0.25 // peak under this share of a big GPU
	fitHeadroom   = 1.2  // a smaller GPU must hold the peak plus 20%
)

// Footprint is what one running job uses now, against what it holds.
type Footprint struct {
	Job model.Job
	// CPU is the busy share of its CPUs so far, Mem its peak memory against
	// the request; -1 when unknown.
	CPU, Mem float64
	MemMB    int64
	GPU      model.GPUUse
	GPUType  string  // Slurm's name, "" when unknown
	VRAMGiB  float64 // one GPU's memory, 0 when unknown
	MIG      bool
	// Fits is a smaller GPU type that would hold the peak, "" for none.
	Fits string
}

// GPUTypeOf is a job's GPU type: its own, else the only GPU type of its
// first node (a node that also has MIG slices gives "").
func GPUTypeOf(j model.Job, nodes []model.Node) string {
	if j.GPUType != "" {
		t, _, _ := strings.Cut(j.GPUType, ",")
		return t
	}
	if len(j.NodeList) == 0 {
		return ""
	}
	for _, n := range nodes {
		if n.Name != j.NodeList[0] {
			continue
		}
		var types []string
		for _, g := range n.GPUs {
			types = append(types, g.Type)
		}
		if len(types) == 1 {
			return types[0]
		}
		return ""
	}
	return ""
}

// HistoryGPUType is a finished job's GPU type: from its allocation, else
// from the node it ran on.
func HistoryGPUType(h model.HistoryJob, nodes []model.Node) string {
	return GPUTypeOf(model.Job{GPUType: h.GPUType, NodeList: h.NodeList}, nodes)
}

// perGPU turns a GPU busy share summed over a job's GPUs into one GPU's.
func perGPU(sum float64, gpus int) float64 {
	return min(sum/float64(max(gpus, 1)), 1)
}

// AccountedGPUUse reads GPU use from an sstat sample; gres/gpuutil and
// gres/gpumem cover all the job's GPUs, so they are split evenly.
func AccountedGPUUse(j model.Job, s model.JobStat) model.GPUUse {
	u := model.UnknownGPUUse()
	u.At = s.At
	if s.HasGPUUtil {
		u.Util = perGPU(s.GPUUtil, j.GPUs)
	}
	if s.GPUMemMB > 0 && j.GPUs > 0 {
		u.MemMB, u.MemSplit = s.GPUMemMB/int64(j.GPUs), j.GPUs > 1
	}
	return u
}

// Footprints builds one row per running job of the user, longest running
// first. stats are sstat samples, gpu monitoring results, by job ID; types
// are the GPU types a smaller GPU may be suggested from.
func Footprints(jobs []model.Job, nodes []model.Node, stats map[string]model.JobStat, gpu map[string]model.GPUUse, vram map[string]float64, types []string) []Footprint {
	var out []Footprint
	for _, j := range jobs {
		if j.State != model.StateRunning {
			continue
		}
		f := Footprint{Job: j, CPU: -1, Mem: -1, GPU: model.UnknownGPUUse()}
		if st, ok := stats[j.ID.Raw]; ok {
			u := LiveEfficiency(j, st)
			f.CPU, f.Mem, f.MemMB = u.CPU, u.Mem, st.MaxRSSMB
			if j.GPUs > 0 {
				f.GPU = AccountedGPUUse(j, st)
			}
		}
		if g, ok := gpu[j.ID.Raw]; ok && j.GPUs > 0 {
			f.GPU = g
		}
		if j.GPUs > 0 {
			f.GPUType = GPUTypeOf(j, nodes)
			f.MIG = units.IsMIG(f.GPUType)
			f.VRAMGiB, _ = units.VRAMGiB(f.GPUType, vram)
			if !f.GPU.MemSplit {
				f.Fits = SmallerGPU(f.GPU.MemPeakMB, f.VRAMGiB, types, vram)
			}
		}
		out = append(out, f)
	}
	slices.SortStableFunc(out, func(a, b Footprint) int {
		return cmp.Or(cmp.Compare(b.Job.GPUs, a.Job.GPUs), cmp.Compare(b.Job.TimeUsed, a.Job.TimeUsed))
	})
	return out
}

// Notes are short tags on what a running GPU job leaves unused.
func (f Footprint) Notes() []string {
	g := f.GPU
	if g.Unused {
		return []string{"GPU unused"}
	}
	var out []string
	if g.Util >= 0 && !f.MIG && 1-g.Util >= GPUIdleNote {
		out = append(out, fmt.Sprintf("idle %d%%", alertPercent(1-g.Util)))
	}
	if peak := g.MemPeakMB; peak >= 0 && f.VRAMGiB > 0 {
		if free := 1 - float64(peak)/1024/f.VRAMGiB; free >= VRAMFreeNote {
			out = append(out, fmt.Sprintf("VRAM %d%% free", alertPercent(free)))
		}
	}
	return out
}

// ClusterGPUTypes lists the whole-GPU types on the nodes. MIG slices are
// left out: they also have a fraction of the compute.
func ClusterGPUTypes(nodes []model.Node) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range nodes {
		for _, g := range n.GPUs {
			if g.Type != "" && !g.MIG && !units.IsMIG(g.Type) && !seen[g.Type] {
				seen[g.Type] = true
				out = append(out, g.Type)
			}
		}
	}
	return out
}

// SmallerGPU is the smallest type among types that holds peakMB with
// headroom and is smaller than a GPU of haveGiB; "" when none is.
func SmallerGPU(peakMB int64, haveGiB float64, types []string, vram map[string]float64) string {
	if peakMB < 0 || haveGiB <= 0 {
		return ""
	}
	need := float64(peakMB) / 1024 * fitHeadroom
	best, bestGiB := "", haveGiB
	for _, t := range types {
		gib, ok := units.VRAMGiB(t, vram)
		if ok && gib >= need && gib < bestGiB {
			best, bestGiB = t, gib
		}
	}
	return best
}

// runSuffix is the trailing run number of a job name ("train_12", "eval-3").
var runSuffix = regexp.MustCompile(`([_-]\d+)+$`)

// BaseName groups runs of one job: the name without a trailing run number.
func BaseName(name string) string {
	if b := runSuffix.ReplaceAllString(name, ""); b != "" {
		return b
	}
	return name
}

// PastRuns is what earlier GPU runs of one job name used.
type PastRuns struct {
	Runs     int
	GPUType  string // of the latest run
	PeakMB   int64  // largest VRAM peak, -1 when unknown
	Split    bool   // PeakMB comes from an even split over GPUs
	Util     float64
	GPUHours float64
	At       time.Time // end of the latest run
}

// PastGPURuns sums the finished GPU runs of name in history, using
// monitoring results (by internal ID) where there are any.
func PastGPURuns(name string, history []model.HistoryJob, past map[string]model.GPUUse) (PastRuns, bool) {
	base := BaseName(name)
	r := PastRuns{PeakMB: -1, Util: -1}
	var utilH, measuredH float64
	for _, h := range history {
		if h.GPUs == 0 || h.State.IsActive() || BaseName(h.Name) != base || !Judged(h) {
			continue
		}
		r.Runs++
		r.GPUHours += h.Eff.GPUHours
		if h.End.After(r.At) {
			r.At, r.GPUType = h.End, h.GPUType
		}
		g := HistoryGPUUse(h, past)
		if g.MemPeakMB >= 0 {
			r.PeakMB = max(r.PeakMB, g.MemPeakMB)
			r.Split = r.Split || g.MemSplit
		}
		if g.Util >= 0 {
			utilH += g.Util * h.Eff.GPUHours
			measuredH += h.Eff.GPUHours
		}
	}
	if measuredH > 0 {
		r.Util = utilH / measuredH
	}
	return r, r.Runs > 0
}

// HistoryGPUUse is a finished job's GPU use: monitoring first, else what
// accounting recorded.
func HistoryGPUUse(h model.HistoryJob, past map[string]model.GPUUse) model.GPUUse {
	if g, ok := past[h.InternalID()]; ok {
		return g
	}
	u := model.UnknownGPUUse()
	u.Util = h.Eff.GPUUtil
	if h.GPUMemMB > 0 && h.GPUs > 0 {
		u.MemPeakMB, u.MemSplit = h.GPUMemMB/int64(h.GPUs), h.GPUs > 1
	}
	return u
}

// WithGPUUse takes a finished job's GPU utilisation from monitoring where
// it has one (as HistoryGPUUse does), so the efficiency and waste figures agree.
func WithGPUUse(h model.HistoryJob, past map[string]model.GPUUse) model.HistoryJob {
	if g, ok := past[h.InternalID()]; ok && h.GPUs > 0 && g.Util >= 0 {
		h.Eff.GPUUtil = g.Util
	}
	return h
}
