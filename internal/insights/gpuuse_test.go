package insights

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nbharathik/slurm-dashboard/internal/model"
)

var gpuNodes = []model.Node{
	{Name: "h1", GPUs: []model.GPUGroup{{Type: "nvidia_h200_nvl", Total: 4}}},
	{Name: "r1", GPUs: []model.GPUGroup{{Type: "nvidia_rtx_pro_6000_blackwell_server_edition", Total: 8}}},
	{Name: "m1", GPUs: []model.GPUGroup{{Type: "1g.16gb", Total: 7, MIG: true}, {Type: "1g.33gb", Total: 4, MIG: true}}},
}

func gpuUse(util, peak float64, memPeakGiB int64) model.GPUUse {
	u := model.UnknownGPUUse()
	u.Util, u.UtilPeak, u.MemMB, u.MemPeakMB = util, peak, memPeakGiB<<10, memPeakGiB<<10
	return u
}

func TestSmallerGPU(t *testing.T) {
	types := ClusterGPUTypes(gpuNodes)
	for _, c := range []struct {
		peakGiB int64
		have    float64
		want    string
	}{
		// MIG slices are never suggested: they also have far less compute.
		{9, 140.4, "nvidia_rtx_pro_6000_blackwell_server_edition"},
		{60, 140.4, "nvidia_rtx_pro_6000_blackwell_server_edition"},
		{100, 140.4, ""}, // only an H200 holds it
		{9, 95.6, ""},    // already the smallest
	} {
		if got := SmallerGPU(c.peakGiB<<10, c.have, types, nil); got != c.want {
			t.Errorf("SmallerGPU(%d GiB of %v) = %q, want %q", c.peakGiB, c.have, got, c.want)
		}
	}
	if SmallerGPU(-1, 140.4, types, nil) != "" {
		t.Error("unknown peak")
	}
	if BigGPUGiB > 79.3 {
		t.Errorf("BigGPUGiB %v misses H100 and A100 80GB", BigGPUGiB)
	}
}

// Accounting sums GPU busy time and memory over the job's GPUs.
func TestAccountedGPUUsePerGPU(t *testing.T) {
	j := model.Job{GPUs: 4}
	u := AccountedGPUUse(j, model.JobStat{GPUUtil: 0.8, HasGPUUtil: true, GPUMemMB: 40 << 10})
	if u.Util != 0.2 || u.MemMB != 10<<10 || !u.MemSplit {
		t.Errorf("accounted = %+v: 4 GPUs at 20%% each, memory an even split", u)
	}
	if got := LiveEfficiency(model.Job{GPUs: 4}, model.JobStat{GPUUtil: 0.8, HasGPUUtil: true}); got.GPU != 0.2 {
		t.Errorf("live GPU = %v", got.GPU)
	}
	if u := AccountedGPUUse(model.Job{GPUs: 1}, model.JobStat{GPUMemMB: 1 << 10}); u.MemSplit {
		t.Error("one GPU: its memory is exact")
	}
	h := model.HistoryJob{GPUs: 2, GPUMemMB: 8 << 10}
	h.ComputeEfficiency(-1)
	if g := HistoryGPUUse(h, nil); !g.MemSplit || g.MemPeakMB != 4<<10 {
		t.Errorf("history = %+v", g)
	}
}

func TestFootprints(t *testing.T) {
	jobs := []model.Job{
		{ID: model.JobID{Raw: "1"}, Name: "train", State: model.StateRunning, GPUs: 1, NodeList: []string{"h1"}, CPUs: 8, TimeUsed: time.Hour},
		{ID: model.JobID{Raw: "2"}, Name: "cpu", State: model.StateRunning, CPUs: 4, TimeUsed: 2 * time.Hour},
		{ID: model.JobID{Raw: "3"}, Name: "idle", State: model.StateRunning, GPUs: 2, GPUType: "nvidia_h200_nvl", TimeUsed: time.Hour},
		{ID: model.JobID{Raw: "4"}, Name: "wait", State: model.StatePending, GPUs: 1},
	}
	stats := map[string]model.JobStat{
		"2": {TotalCPU: 4 * time.Hour},
		"3": {GPUUtil: 0.8, HasGPUUtil: true, GPUMemMB: 40 << 10},
	}
	mon := map[string]model.GPUUse{"1": gpuUse(0.9, 1, 9)}
	got := Footprints(jobs, gpuNodes, stats, mon, nil, ClusterGPUTypes(gpuNodes))
	if len(got) != 3 || got[0].Job.ID.Raw != "3" || got[2].Job.ID.Raw != "2" {
		t.Fatalf("order = %+v", got)
	}
	idle, train, cpu := got[0], got[1], got[2]
	// Accounting covers both GPUs: 40 GiB in all is 20 GiB per GPU on average,
	// which says nothing about the busiest one, so no smaller GPU is suggested.
	if idle.GPU.Util != 0.4 || idle.GPU.MemMB != 20<<10 || idle.GPU.MemPeakMB != -1 || idle.Fits != "" {
		t.Errorf("accounted = %+v, fits %q", idle.GPU, idle.Fits)
	}
	if train.GPUType != "nvidia_h200_nvl" || train.VRAMGiB != 140.4 || train.Fits != "nvidia_rtx_pro_6000_blackwell_server_edition" {
		t.Errorf("train = %+v", train)
	}
	if n := train.Notes(); !slices.Equal(n, []string{"VRAM 94% free"}) {
		t.Errorf("train notes = %v", n)
	}
	if n := idle.Notes(); !slices.Equal(n, []string{"idle 60%"}) {
		t.Errorf("idle notes = %v", n)
	}
	if cpu.CPU != 0.5 || cpu.GPUType != "" || cpu.Notes() != nil {
		t.Errorf("cpu = %+v", cpu)
	}
	unused := Footprint{GPU: model.GPUUse{Unused: true}}
	if n := unused.Notes(); !slices.Equal(n, []string{"GPU unused"}) {
		t.Errorf("unused notes = %v", n)
	}
}

func TestPastGPURuns(t *testing.T) {
	end := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	run := func(id, name string, util float64, gpuMemMB int64) model.HistoryJob {
		h := model.HistoryJob{
			ID: model.JobID{Raw: id}, Name: name, State: model.StateCompleted, GPUs: 1, GPUType: "nvidia_h200_nvl",
			Elapsed: time.Hour, End: end, GPUMemMB: gpuMemMB,
		}
		h.ComputeEfficiency(util)
		return h
	}
	hist := []model.HistoryJob{
		run("1", "train_1", 0.2, 0),
		run("2", "train-2", -1, 8<<10),
		run("3", "eval", 0.9, 0),
	}
	past := map[string]model.GPUUse{"1": gpuUse(0.2, 0.5, 12)}
	r, ok := PastGPURuns("train_3", hist, past)
	if !ok || r.Runs != 2 || r.PeakMB != 12<<10 || r.Util != 0.2 || r.GPUType != "nvidia_h200_nvl" {
		t.Fatalf("runs = %+v", r)
	}
	if _, ok := PastGPURuns("other", hist, past); ok {
		t.Error("no runs of another name")
	}
	if got := WithGPUUse(run("4", "x", -1, 0), map[string]model.GPUUse{"4": gpuUse(0.3, 1, 1)}); got.Eff.GPUUtil != 0.3 {
		t.Errorf("WithGPUUse = %v", got.Eff.GPUUtil)
	}
	// One source order everywhere: monitoring first, like HistoryGPUUse.
	both := run("5", "x", 0.5, 0)
	mon := map[string]model.GPUUse{"5": gpuUse(0.2, 1, 1)}
	if got := WithGPUUse(both, mon); got.Eff.GPUUtil != HistoryGPUUse(both, mon).Util {
		t.Errorf("WithGPUUse = %v, HistoryGPUUse = %v", got.Eff.GPUUtil, HistoryGPUUse(both, mon).Util)
	}
}

func TestGPUAlerts(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	job := func(id string, used time.Duration) model.Job {
		return model.Job{ID: model.JobID{Raw: id}, Name: "j" + id, State: model.StateRunning, GPUs: 1, GPUType: "nvidia_h200_nvl", TimeUsed: used}
	}
	in := Input{
		Now: now, Waste: true, Nodes: gpuNodes, FitTypes: ClusterGPUTypes(gpuNodes),
		MyJobs: []model.Job{job("1", 10*time.Minute), job("2", time.Hour), job("3", time.Hour), job("4", time.Hour), job("5", 10*time.Minute)},
		GPU: map[string]model.GPUUse{
			"1": {Unused: true},
			"2": gpuUse(0.05, 0.1, 50),
			"3": gpuUse(0.8, 0.9, 9),
			"4": gpuUse(0.8, 0.9, 90),
			"5": gpuUse(0.05, 0.1, 9), // too young to judge
		},
	}
	kinds := map[string]string{}
	for _, a := range Compute(in) {
		kinds[a.JobID] = a.Kind + ": " + a.Message
	}
	if !strings.HasPrefix(kinds["1"], "gpu-unused") || !strings.HasPrefix(kinds["2"], "gpu-idle") ||
		!strings.HasPrefix(kinds["3"], "gpu-oversized") || !strings.Contains(kinds["3"], "would do") || strings.Contains(kinds["3"], "MIG") {
		t.Errorf("alerts = %v", kinds)
	}
	if _, ok := kinds["4"]; ok {
		t.Errorf("a well-used job was flagged: %v", kinds["4"])
	}
	if _, ok := kinds["5"]; ok {
		t.Errorf("a young job was flagged: %v", kinds["5"])
	}
	in.Waste = false
	if len(Compute(in)) != 0 {
		t.Error("warn_waste off turns the GPU alerts off")
	}

	task := func(raw, spec string) model.Job {
		j := job(raw, time.Hour)
		j.ID.ArrayJobID, j.ID.TaskSpec = 7, spec
		return j
	}
	got := Compute(Input{
		Now: now, Waste: true, MyJobs: []model.Job{task("7_1", "1"), task("7_2", "2")},
		Own: map[string]string{"7_1": "71", "7_2": "72"}, GPU: map[string]model.GPUUse{"71": {Unused: true}, "72": {Unused: true}},
	})
	if len(got) != 1 || got[0].JobID != "7_1" || got[0].Key != "gpu-unused:7" {
		t.Errorf("array alerts = %+v, want one for the array", got)
	}
}
