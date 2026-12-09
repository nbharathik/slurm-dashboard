package state

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nbharathik/slurm-dashboard/internal/metrics"
	"github.com/nbharathik/slurm-dashboard/internal/model"
)

// Where GPU use comes from (Store.GPUBackend).
const (
	GPUFromMonitoring = "monitoring"
	GPUFromAccounting = "accounting"
)

// GPUData is GPU use from monitoring: running jobs by job ID, finished
// jobs by internal ID.
type GPUData struct {
	Live map[string]model.GPUUse
	Past map[string]model.GPUUse
}

// GPUMaxAge is how old a running job's figures may be and still be shown.
const GPUMaxAge = 15 * time.Minute

// LiveUse is a running job's use, unless it is older than GPUMaxAge.
func (d GPUData) LiveUse(id string, now time.Time) (model.GPUUse, bool) {
	u, ok := d.Live[id]
	return u, ok && (u.At.IsZero() || now.Sub(u.At) <= GPUMaxAge)
}

// FreshLive is Live without figures older than GPUMaxAge.
func (d GPUData) FreshLive(now time.Time) map[string]model.GPUUse {
	out := make(map[string]model.GPUUse, len(d.Live))
	for id := range d.Live {
		if u, ok := d.LiveUse(id, now); ok {
			out[id] = u
		}
	}
	return out
}

// PartialError is an error from a collection that still returned data.
type PartialError struct{ Err error }

func (e *PartialError) Error() string { return e.Err.Error() }
func (e *PartialError) Unwrap() error { return e.Err }

const (
	// maxGPUPast bounds the finished jobs kept; a 30-day history rarely has more.
	maxGPUPast = 5000
	// scrapeLag is how long after a job ends an empty answer is asked again.
	scrapeLag = 15 * time.Minute
	// pastTries is how often a failing finished job is asked before it is given up.
	pastTries = 3
)

// GPUCollector reads GPU use of the user's jobs from monitoring. Finished
// jobs never change, so each is asked about once.
type GPUCollector struct {
	Metrics *metrics.Client

	mu    sync.Mutex
	past  map[string]model.GPUUse
	fails map[string]int
	live  map[string]model.GPUUse
}

// pickPast keeps the known finished jobs and lists the ones to ask about,
// newest first, up to limit in all.
func pickPast(past map[string]model.GPUUse, finished []metrics.Job, limit int) (map[string]model.GPUUse, []metrics.Job) {
	newest := slices.Clone(finished)
	slices.SortStableFunc(newest, func(a, b metrics.Job) int { return b.End.Compare(a.End) })
	keep := make(map[string]model.GPUUse, min(len(newest), limit))
	var todo []metrics.Job
	for _, j := range newest {
		if len(keep)+len(todo) >= limit {
			break
		}
		if u, ok := past[j.ID]; ok {
			keep[j.ID] = u
		} else {
			todo = append(todo, j)
		}
	}
	return keep, todo
}

// noData reports a result without a single figure.
func noData(u model.GPUUse) bool {
	return !u.Unused && u.MemPeakMB < 0 && u.UtilPeak < 0 && !u.HasHost()
}

// Collect asks about the running jobs every time and about finished jobs
// not seen before. Both lists come from the user's own queue and history.
// When some queries fail, what did arrive is returned with a PartialError.
func (g *GPUCollector) Collect(ctx context.Context, running, finished []metrics.Job) (GPUData, error) {
	g.mu.Lock()
	keep, todo := pickPast(g.past, finished, maxGPUPast)
	g.past = keep // jobs that left the history range are dropped
	if g.fails == nil {
		g.fails = map[string]int{}
	}
	g.mu.Unlock()

	var firstErr error
	live, err := g.Metrics.Live(ctx, running)
	if err != nil {
		firstErr = err
	}
	var got map[string]model.GPUUse
	if len(todo) > 0 {
		got, err = g.Metrics.Past(ctx, todo)
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	now := time.Now()

	g.mu.Lock()
	defer g.mu.Unlock()
	for _, j := range todo {
		u, ok := got[j.ID]
		switch {
		case ok && (!noData(u) || now.Sub(j.End) > scrapeLag):
			g.past[j.ID] = u
			delete(g.fails, j.ID)
		case !ok && err != nil:
			if g.fails[j.ID]++; g.fails[j.ID] >= pastTries {
				g.past[j.ID] = model.UnknownGPUUse()
				delete(g.fails, j.ID)
			}
		}
	}
	if len(g.fails) > maxGPUPast {
		clear(g.fails)
	}
	if firstErr == nil {
		g.live = live
	} else {
		// Keep the last figures of jobs still running; LiveUse hides them once old.
		merged := make(map[string]model.GPUUse, len(running))
		for _, j := range running {
			if u, ok := live[j.ID]; ok {
				merged[j.ID] = u
			} else if u, ok := g.live[j.ID]; ok {
				merged[j.ID] = u
			}
		}
		g.live, live = merged, merged
	}
	data := GPUData{Live: live, Past: maps.Clone(g.past)}
	if firstErr != nil {
		if len(data.Live) == 0 && len(data.Past) == 0 {
			return GPUData{}, firstErr
		}
		return data, &PartialError{firstErr}
	}
	return data, nil
}

// MonitoredRunning lists the user's running jobs that monitoring can be
// asked about (plain job numbers; array tasks have no number in squeue).
func MonitoredRunning(jobs []model.Job, user string, now time.Time) []metrics.Job {
	return MonitoredRunningOwn(jobs, user, now, nil, nil)
}

// MonitoredRunningOwn also lists running array tasks, by their own job
// numbers from own (ArrayOwn); a task without one is left out. holders are
// the GPUs the cluster query shows per job number: squeue's %b is empty for
// --gpus jobs, so a job there with GPUs counts as a GPU job too.
func MonitoredRunningOwn(jobs []model.Job, user string, now time.Time, own map[string]string, holders map[string]int) []metrics.Job {
	var out []metrics.Job
	for _, j := range jobs {
		if j.State != model.StateRunning || !j.OwnedBy(user) {
			continue
		}
		id := j.ID.Raw
		if o, ok := own[id]; ok && j.ID.IsArray() {
			id = o
		} else if !j.ID.IsPlain() {
			continue
		}
		start := j.StartTime
		if start.IsZero() {
			start = now.Add(-j.TimeUsed)
		}
		out = append(out, metrics.Job{ID: id, Start: start, GPU: j.GPUs > 0 || holders[id] > 0})
	}
	return out
}

// GPUHolders maps job numbers to the GPUs the cluster query shows them
// holding, for jobs that hold any.
func GPUHolders(running []model.RunningJob) map[string]int {
	out := map[string]int{}
	for _, r := range running {
		if r.GPUs > 0 {
			out[r.ID.Raw] = r.GPUs
		}
	}
	return out
}

// MonitoredFinished lists the finished jobs of the user's history that ran.
func MonitoredFinished(jobs []model.HistoryJob) []metrics.Job {
	var out []metrics.Job
	for _, h := range jobs {
		if !h.State.IsActive() && h.State != model.StatePending && !h.Start.IsZero() && !h.End.IsZero() {
			out = append(out, metrics.Job{ID: h.InternalID(), Start: h.Start, End: h.End, GPU: h.GPUs > 0})
		}
	}
	return out
}

// HasGPU reports whether any of jobs holds GPUs.
func HasGPU(jobs []metrics.Job) bool {
	for _, j := range jobs {
		if j.GPU {
			return true
		}
	}
	return false
}
