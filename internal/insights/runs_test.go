package insights

import (
	"testing"

	"github.com/nbharathik/slurm-dashboard/internal/model"
)

func TestGroupRuns(t *testing.T) {
	jobs := []model.HistoryJob{
		job("1", model.StateCompleted, "gpu", 2, 8, 0.1, 8192, 2048, 1, "h200", 0.5),
		job("2", model.StateTimeout, "gpu", 2, 8, 0.1, 8192, 2048, 1, "h200", 0.1),
		job("3", model.StateCompleted, "cpu", 1, 4, 0.5, 4096, 1024, 0, "", -1),
		{ID: model.JobID{Raw: "4"}, State: model.StateRunning},
	}
	jobs[0].Name, jobs[1].Name, jobs[2].Name = "train_1", "train-2", "prep"
	past := map[string]model.GPUUse{"2": {Util: 0.1, UtilPeak: 0.3, MemMB: 9 << 10, MemPeakMB: 12 << 10}}
	g := GroupRuns(jobs, nil, past)
	if len(g) != 2 {
		t.Fatalf("groups = %+v", g)
	}
	train, prep := g[0], g[1]
	// GPU hours 2+2; idle 2×0.5 + 2×0.9 = 2.8; utilisation hour-weighted.
	if train.Name != "train" || train.GPUType != "h200" || train.Jobs != 2 || train.Failed != 1 ||
		!near(train.GPUHours, 4) || !near(train.IdleGPUHours, 2.8) || !near(train.Util, 0.3) ||
		train.UtilPeak != 0.5 || train.VRAMPeakMB != 12<<10 || train.IdleCPUHours != -1 {
		t.Errorf("train = %+v", train)
	}
	if prep.Name != "prep" || !near(prep.IdleCPUHours, 2) || prep.Util != -1 || prep.Mem != 0.25 {
		t.Errorf("prep = %+v", prep)
	}
	types := GPUTypeUse(jobs, nil, past)
	if len(types) != 1 || types[0].Type != "h200" || !near(types[0].Hours, 4) || !near(types[0].Idle, 2.8) {
		t.Errorf("types = %+v", types)
	}
}
