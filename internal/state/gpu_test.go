package state

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nbharathik/slurm-dashboard/internal/metrics"
	"github.com/nbharathik/slurm-dashboard/internal/model"
)

// Finished jobs are asked about once, and dropped when they leave the history.
func TestGPUCollectorCachesFinishedJobs(t *testing.T) {
	var pastQueries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.FormValue("query"); strings.Contains(q, "avg_over_time") || r.FormValue("time") != "" {
			pastQueries.Add(1)
		}
		_, _ = fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"jobid":"7"},"value":[1,"1073741824"]}]}}`)
	}))
	defer srv.Close()
	c, err := metrics.New(metrics.Options{URL: srv.URL, MemMetric: "m", UtilMetric: "u", JobLabel: "jobid"})
	if err != nil {
		t.Fatal(err)
	}
	g := &GPUCollector{Metrics: c}
	end := time.Now().Add(-time.Hour)
	finished := []metrics.Job{{ID: "7", Start: end.Add(-time.Hour), End: end, GPU: true}}
	d, err := g.Collect(context.Background(), nil, finished)
	if err != nil || d.Past["7"].MemPeakMB != 1024 {
		t.Fatalf("first = %+v %v", d, err)
	}
	asked := pastQueries.Load()
	if _, err := g.Collect(context.Background(), nil, finished); err != nil || pastQueries.Load() != asked {
		t.Fatalf("a finished job was asked about again (%d queries, then %d)", asked, pastQueries.Load())
	}
	if d, _ := g.Collect(context.Background(), nil, nil); len(d.Past) != 0 || len(g.past) != 0 {
		t.Errorf("a job out of the history range is kept: %+v", d.Past)
	}
}

// An empty answer right after a job ends may only mean it was not scraped
// yet: it is asked again. Older empty answers are kept.
func TestGPUCollectorRetriesRecentEmpty(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if _, sel, ok := strings.Cut(r.FormValue("query"), `jobid=~"`); ok {
			sel, _, _ = strings.Cut(sel, `"`)
			for _, id := range strings.Split(sel, "|") {
				asked[id]++
			}
		}
		_, _ = fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	}))
	defer srv.Close()
	c, err := metrics.New(metrics.Options{URL: srv.URL, MemMetric: "m", UtilMetric: "u", JobLabel: "jobid"})
	if err != nil {
		t.Fatal(err)
	}
	g := &GPUCollector{Metrics: c}
	now := time.Now()
	finished := []metrics.Job{
		{ID: "1", Start: now.Add(-time.Hour), End: now.Add(-2 * time.Minute), GPU: true},
		{ID: "2", Start: now.Add(-3 * time.Hour), End: now.Add(-2 * time.Hour), GPU: true},
	}
	for range 2 {
		if _, err := g.Collect(context.Background(), nil, finished); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if asked["1"] != 2*asked["2"] || asked["2"] == 0 {
		t.Errorf("asked %v: the job that just ended is asked again, the old one once", asked)
	}
}

// The newest finished jobs are kept when there are more than the cap.
func TestPickPastPrefersNewest(t *testing.T) {
	now := time.Now()
	var finished []metrics.Job
	for i := range 4 {
		finished = append(finished, metrics.Job{ID: fmt.Sprint(i), End: now.Add(time.Duration(i) * time.Hour)})
	}
	keep, todo := pickPast(map[string]model.GPUUse{"0": {}}, finished, 2)
	if len(keep) != 0 || len(todo) != 2 || todo[0].ID != "3" || todo[1].ID != "2" {
		t.Errorf("keep %v, todo %+v", keep, todo)
	}
}

// A failed live query keeps the finished jobs' figures and reports the error.
func TestGPUPartialDataKept(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("time") == "" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_, _ = fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"jobid":"7"},"value":[1,"1073741824"]}]}}`)
	}))
	defer srv.Close()
	c, err := metrics.New(metrics.Options{URL: srv.URL, MemMetric: "m", UtilMetric: "u", JobLabel: "jobid"})
	if err != nil {
		t.Fatal(err)
	}
	g := &GPUCollector{Metrics: c}
	end := time.Now().Add(-time.Hour)
	d, err := g.Collect(context.Background(), []metrics.Job{{ID: "8", Start: end, GPU: true}},
		[]metrics.Job{{ID: "7", Start: end.Add(-time.Hour), End: end, GPU: true}})
	var src Source[GPUData]
	src.apply(Update{Data: d, Err: err, At: time.Now()})
	if src.Err == nil || src.Data.Past["7"].MemPeakMB != 1024 {
		t.Errorf("source = %+v: finished figures dropped with the live error", src)
	}
}

// Figures older than GPUMaxAge are not shown as current.
func TestLiveUseAgeGate(t *testing.T) {
	now := time.Now()
	d := GPUData{Live: map[string]model.GPUUse{"1": {At: now.Add(-time.Minute)}, "2": {At: now.Add(-GPUMaxAge - time.Minute)}}}
	if _, ok := d.LiveUse("1", now); !ok {
		t.Error("a recent figure was hidden")
	}
	if _, ok := d.LiveUse("2", now); ok {
		t.Error("an old figure was shown as current")
	}
	if got := d.FreshLive(now); len(got) != 1 {
		t.Errorf("fresh = %v", got)
	}
}

// An array task is asked about by its own number, and a --gpus job (no GPUs
// in squeue's %b) is a GPU job when the cluster query shows it holding some.
func TestMonitoredArrayTasksAndHolders(t *testing.T) {
	now := time.Now()
	jobs := []model.Job{
		{ID: model.JobID{Raw: "2_3", ArrayJobID: 2, TaskSpec: "3"}, User: "me", State: model.StateRunning},
		{ID: model.JobID{Raw: "2_4", ArrayJobID: 2, TaskSpec: "4"}, User: "me", State: model.StateRunning},
		{ID: model.JobID{Raw: "9"}, User: "me", State: model.StateRunning},
	}
	own := map[string]string{"2_3": "26"}
	holders := state0Holders([]model.RunningJob{{ID: model.JobID{Raw: "26"}, GPUs: 2}, {ID: model.JobID{Raw: "9"}, GPUs: 1}})
	got := MonitoredRunningOwn(jobs, "me", now, own, holders)
	if len(got) != 2 || got[0].ID != "26" || !got[0].GPU || got[1].ID != "9" || !got[1].GPU {
		t.Errorf("monitored = %+v (a task without its number is left out)", got)
	}
}

func state0Holders(r []model.RunningJob) map[string]int { return GPUHolders(r) }

func TestGPUJobLists(t *testing.T) {
	now := time.Now()
	jobs := []model.Job{
		{ID: model.JobID{Raw: "1"}, User: "me", State: model.StateRunning, GPUs: 1, TimeUsed: time.Hour},
		{ID: model.JobID{Raw: "2_3", TaskSpec: "3"}, User: "me", State: model.StateRunning, GPUs: 1},
		{ID: model.JobID{Raw: "3"}, User: "other", State: model.StateRunning, GPUs: 1},
		{ID: model.JobID{Raw: "4"}, User: "me", State: model.StateRunning},
	}
	got := MonitoredRunning(jobs, "me", now)
	if len(got) != 2 || got[0].ID != "1" || !got[0].GPU || !got[0].Start.Equal(now.Add(-time.Hour)) || got[1].ID != "4" || got[1].GPU {
		t.Errorf("running = %+v", got)
	}
	if !HasGPU(got) || HasGPU(got[1:]) {
		t.Error("HasGPU")
	}
	hist := []model.HistoryJob{
		{ID: model.JobID{Raw: "5_1"}, RawID: "6", GPUs: 1, State: model.StateCompleted, Start: now.Add(-2 * time.Hour), End: now},
		{ID: model.JobID{Raw: "7"}, GPUs: 1, State: model.StateRunning, Start: now},
		{ID: model.JobID{Raw: "8"}, State: model.StateCompleted, Start: now, End: now},
	}
	if got := MonitoredFinished(hist); len(got) != 2 || got[0].ID != "6" || !got[0].GPU || got[1].ID != "8" || got[1].GPU {
		t.Errorf("finished = %+v", got)
	}
}
