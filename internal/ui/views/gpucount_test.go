package views

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/nbharathik/slurm-dashboard/internal/config"
	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/state"
	"github.com/nbharathik/slurm-dashboard/internal/ui/keys"
	"github.com/nbharathik/slurm-dashboard/internal/ui/theme"
)

// Folded and unfolded rows, group headings and the summary agree on GPUs.
func TestQueueGPUTotalsMatchWhenFolded(t *testing.T) {
	id := func(raw string, arr uint64, task string) model.JobID {
		return model.JobID{Raw: raw, ArrayJobID: arr, TaskSpec: task}
	}
	jobs := []model.Job{
		{ID: id("900_0", 900, "0"), User: "a", Name: "arr", State: model.StateRunning, CPUs: 4, GPUs: 1},
		{ID: id("900_[1-4]", 900, "[1-4]"), User: "a", Name: "arr", State: model.StatePending, CPUs: 4, GPUs: 1},
		{ID: id("901", 901, ""), User: "b", Name: "big", State: model.StateRunning, Nodes: 2, CPUs: 64, GPUs: 0},
	}
	st := &state.Store{User: "a"}
	st.AllJobs.Data, st.AllJobs.Has = jobs, true
	// 901 asked with --gpus=8, which squeue -o does not show; the cluster query does.
	st.Cluster.Data.Jobs = []model.RunningJob{{ID: id("901", 901, ""), GPUs: 8}, {ID: id("900_0", 900, "0"), GPUs: 1}}
	st.Cluster.Has = true
	ctx := &Context{Store: st, Config: config.Default(), Keys: keys.Default(), Theme: theme.New(theme.Dark, true, true, true)}

	v := NewQueue(ctx)
	v.groupBy = "user"
	v.Refresh(ctx)
	cells := func(id string) map[string]string {
		for _, r := range v.table.Rows {
			if r.ID == id {
				return r.Cells
			}
		}
		t.Fatalf("no row %s", id)
		return nil
	}
	plain := func(s string) string { return strings.TrimSpace(ansi.Strip(s)) }
	// Running tasks hold 1 GPU; the 4 pending ones wait.
	if got := plain(cells("arr:900")["gpus"]); got != "1" {
		t.Errorf("folded array GPUs = %q, want 1 in use", got)
	}
	if got := plain(cells("arr:900")["res"]); got != "1 GPU 4 CPU" {
		t.Errorf("folded array res = %q", got)
	}
	if got := plain(cells("arr:900")["reason"]); !strings.HasPrefix(got, "+4 waiting") {
		t.Errorf("folded array where = %q", got)
	}
	h := cells("grp:a")
	if got := plain(h["res"]); got != "1 GPU 4 CPU" || plain(h["name"]) != "5 jobs" || plain(h["reason"]) != "+4 GPU 16 CPU waiting" {
		t.Errorf("user a heading = %v", h)
	}
	if got := plain(cells("901")["gpus"]); got != "8" {
		t.Errorf("--gpus job = %q, want the allocated 8", got)
	}

	v.expanded[900] = true
	v.Refresh(ctx)
	if a, b := plain(cells("900_0")["gpus"]), plain(cells("900_[1-4]")["gpus"]); a != "1" || b != "4" {
		t.Errorf("unfolded GPUs = %q + %q, want 1 + 4", a, b)
	}

	for _, u := range v.summary.users {
		if u.user == "b" && u.gpus != 8 {
			t.Errorf("summary for b = %+v", u)
		}
	}

	f, _ := ParseFilter("gpu:>0")
	v.filter = f
	v.Refresh(ctx)
	if _, ok := v.lookup("901"); !ok || !hasRow(v, "901") {
		t.Error("gpu:>0 must keep a running --gpus job")
	}
}

// A card on a pending range stays open when a task starts and the range
// is renamed; it closes when the array is gone.
func TestCardFollowsRenamedPendingRange(t *testing.T) {
	pend := func(raw, spec string) model.Job {
		return model.Job{ID: model.JobID{Raw: raw, ArrayJobID: 815, TaskSpec: spec}, User: "a", State: model.StatePending}
	}
	st := &state.Store{User: "a"}
	st.AllJobs.Data, st.AllJobs.Has = []model.Job{pend("815_[3-9]", "[3-9]")}, true
	ctx := &Context{Store: st, Config: config.Default(), Keys: keys.Default(), Theme: theme.New(theme.Dark, true, true, true)}
	v := NewQueue(ctx)
	v.Refresh(ctx)
	v.detail, v.detailID = true, "815_[3-9]"
	st.AllJobs.Data = []model.Job{pend("815_[4-9]", "[4-9]"), {ID: model.JobID{Raw: "815_3", ArrayJobID: 815, TaskSpec: "3"}, User: "a", State: model.StateRunning}}
	v.Refresh(ctx)
	if !v.detail || v.detailID != "815_[4-9]" {
		t.Fatalf("card = %v %q", v.detail, v.detailID)
	}
	st.AllJobs.Data = []model.Job{{ID: model.JobID{Raw: "7", ArrayJobID: 7}, User: "a", State: model.StateRunning}}
	v.Refresh(ctx)
	if v.detail {
		t.Fatal("card stayed open after the array left")
	}
}

// The card tells what one task asks for, what runs and what waits.
func TestArrayLoadLines(t *testing.T) {
	task := func(raw, spec string, s model.JobState) model.Job {
		return model.Job{ID: model.JobID{Raw: raw, ArrayJobID: 815, TaskSpec: spec}, User: "a", State: s, CPUs: 8, GPUs: 1}
	}
	ctx := &Context{Store: &state.Store{User: "a"}, Config: config.Default(), Keys: keys.Default(), Theme: theme.New(theme.Dark, true, true, true)}
	v := NewQueue(ctx)
	v.jobs = []model.Job{task("815_1", "1", model.StateRunning), task("815_2", "2", model.StateRunning), task("815_[3-9]", "[3-9]", model.StatePending)}
	got := ""
	for _, l := range v.arrayLoadLines(ctx, v.jobs[0]) {
		got += ansi.Strip(l) + "\n"
	}
	want := "Each task: 1 GPU, 8 CPUs\nIn use: 2 GPUs, 16 CPUs | Waiting: 7 GPUs, 56 CPUs\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	v.jobs = v.jobs[2:]
	if got := v.arrayLoadLines(ctx, v.jobs[0]); len(got) != 2 || strings.Contains(ansi.Strip(got[1]), "In use") {
		t.Errorf("all pending = %q", got)
	}
	v.jobs = v.jobs[:0]
	if got := v.arrayLoadLines(ctx, task("815_1", "1", model.StateRunning)); got != nil {
		t.Errorf("single task = %q", got)
	}
}

func hasRow(v *Jobs, id string) bool {
	for _, r := range v.table.Rows {
		if r.ID == id {
			return true
		}
	}
	return false
}
