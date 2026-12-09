package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nbharathik/slurm-dashboard/internal/config"
	"github.com/nbharathik/slurm-dashboard/internal/execx"
	"github.com/nbharathik/slurm-dashboard/internal/insights"
	"github.com/nbharathik/slurm-dashboard/internal/metrics"
	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/notify"
	"github.com/nbharathik/slurm-dashboard/internal/slurm/parse"
	"github.com/nbharathik/slurm-dashboard/internal/state"
	"github.com/nbharathik/slurm-dashboard/internal/storage"
	"github.com/nbharathik/slurm-dashboard/internal/ui"
	"github.com/nbharathik/slurm-dashboard/internal/ui/views"
)

// viewState is what collectors need to know about the UI. The UI updates
// it through OnViewState; collectors read it from their goroutines.
type viewState struct {
	mu           sync.Mutex
	detailID     string
	detailVerify bool
	historyDays  int
	pendingParts []string
	// running holds the IDs of the user's plain running jobs old enough to
	// judge (see statAge), for the mystats collector; warnWaste is the
	// warn_waste setting.
	running   []string
	warnWaste bool
	// gpuRunning and gpuFinished are the GPU jobs monitoring is asked
	// about; with gpuStat (GPU use from accounting) sstat samples the
	// running ones every minute instead.
	gpuStat                 bool
	gpuRunning, gpuFinished []metrics.Job
	// arrayTasks are the user's running array task IDs, sorted; own maps
	// them ("13_1") to their own job numbers (see Sources.ArrayOwn) and
	// ownAsked is the set own was read for, so it is read again only when
	// the running tasks change.
	arrayTasks, ownAsked []string
	own                  map[string]string
	ownFailed            time.Time // last failed read, retried after ownRetry
	myJobs               []model.Job
	// holders are the GPUs each running job holds by the cluster query, which
	// shows --gpus jobs that squeue -o does not.
	holders map[string]int
	// notify (a notice or hook on job end) and hasJobs keep the user's jobs
	// query lightly idle, so notices stay timely when sdash is left alone.
	notify, hasJobs bool
	// The job card's live usage is sampled less often than the card itself.
	statID string
	statAt time.Time
	stat   *model.JobStat
	// fromAll holds the pending jobs of the last everyone's-jobs query,
	// so queue ranks need no query of their own while it is fresh.
	fromAll   []parse.PendingJob
	fromAllAt time.Time
}

func (v *viewState) set(fn func(v *viewState)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	fn(v)
}

func (v *viewState) get() viewState {
	v.mu.Lock()
	defer v.mu.Unlock()
	return viewState{
		detailID: v.detailID, detailVerify: v.detailVerify, historyDays: v.historyDays, pendingParts: slices.Clone(v.pendingParts), fromAll: v.fromAll, fromAllAt: v.fromAllAt,
		running: slices.Clone(v.running), warnWaste: v.warnWaste, notify: v.notify, hasJobs: v.hasJobs,
		gpuStat: v.gpuStat, gpuRunning: slices.Clone(v.gpuRunning), gpuFinished: slices.Clone(v.gpuFinished),
		arrayTasks: slices.Clone(v.arrayTasks), ownAsked: slices.Clone(v.ownAsked), own: maps.Clone(v.own), holders: maps.Clone(v.holders),
		ownFailed: v.ownFailed, myJobs: v.myJobs,
	}
}

// onViewState handles the UI's view-state messages.
func (v *viewState) onViewState(msg tea.Msg) {
	switch m := msg.(type) {
	case views.DetailMsg:
		v.set(func(v *viewState) {
			if v.detailID != m.ID {
				v.detailVerify = m.ID != ""
				v.statID, v.stat = "", nil // a newly opened card samples at once
			}
			v.detailID = m.ID
		})
	case views.HistoryRangeMsg:
		v.set(func(v *viewState) { v.historyDays = m.Days })
	}
}

// collectDetail refreshes an expired ownership witness only when a panel opens.
func (v *viewState) collectDetail(ctx context.Context, src *state.Sources, usage bool) (state.Detail, error) {
	v.mu.Lock()
	id, verify := v.detailID, v.detailVerify
	v.detailVerify = false
	v.mu.Unlock()
	d := state.Detail{ID: id}
	snapshot := state.SnapshotPrivate(ctx)
	if verify {
		if _, err := src.OwnJob(snapshot, id); err != nil {
			if _, err := src.OwnJob(ctx, id); err != nil {
				return d, err
			}
		}
	}
	job, err := src.JobDetail(snapshot, id)
	if err != nil {
		return d, err
	}
	d.Job = job
	if job != nil && job.State == model.StateRunning && usage {
		// Usage is best effort (a job without steps has none yet), and is
		// sampled at most every statEvery for the open card.
		v.mu.Lock()
		cached, fresh := v.stat, v.statID == id && time.Since(v.statAt) < statEvery
		v.mu.Unlock()
		if fresh {
			d.Stat = cached
		} else {
			d.Stat, _ = src.JobStat(snapshot, id)
			v.set(func(v *viewState) { v.statID, v.statAt, v.stat = id, time.Now(), d.Stat })
		}
	}
	return d, nil
}

// detailEvery is how often an open job card refreshes, and statEvery how
// often its live usage is sampled; both also refresh on open and on r.
const (
	detailEvery = 30 * time.Second
	statEvery   = time.Minute
)

// intervalMap names each source's interval for a refresh speed.
func intervalMap(iv config.Intervals) map[string]time.Duration {
	return map[string]time.Duration{
		"myjobs": iv.MyJobs, "alljobs": iv.AllJobs, "cluster": iv.Cluster, "queuerank": iv.QueueRank,
		"nodes": iv.Nodes, "partitions": iv.Partitions, "reservations": iv.Resv,
		"arrayown": iv.MyJobs, "jobdetail": max(detailEvery, iv.MyJobs), "history": iv.History, "fairshare": iv.Fairshare, "sprio": iv.Fairshare,
		"storage": iv.Storage, "limits": 10 * time.Minute, "mystats": iv.Stats, "groups": time.Hour,
		"sdiag": 2 * time.Minute, "gpuuse": max(iv.Stats/5, time.Minute),
	}
}

// hiddenGPU is how often GPU use refreshes while neither Jobs nor Usage is
// open, for the GPU alerts.
const hiddenGPU = 5 * time.Minute

// overviewCallsPerMinute estimates the Slurm calls a minute with the
// Overview open and pending jobs queued; TestDoctorEstimate keeps it near
// the simulated hour.
func overviewCallsPerMinute(iv config.Intervals) float64 {
	if iv.Manual {
		return 0
	}
	per := func(d time.Duration) float64 { return time.Minute.Seconds() / max(d, state.Floor).Seconds() }
	return per(iv.MyJobs) + per(iv.Cluster) + per(iv.Nodes) + per(iv.QueueRank) +
		per(iv.Partitions) + per(iv.Resv) + per(iv.Fairshare) +
		per(max(iv.History, 30*time.Minute)) + per(max(iv.Fairshare, 10*time.Minute))
}

// addCollectors registers data sources and their refresh intervals.
func addCollectors(s *state.Scheduler, src *state.Sources, site parse.ClusterInfo, iv *state.Intervals, vs *viewState,
	storageFn func(context.Context) ([]model.Quota, error), gpu *state.GPUCollector,
) {
	fixed := func(name string) func() time.Duration { return func() time.Duration { return iv.Get(name) } }
	add := func(name string, opt state.Options, fn func(ctx context.Context) (any, error)) {
		s.Add(state.Func{N: name, I: fixed(name), Fn: fn}, opt)
	}
	caps := src.Cmd.Caps

	add("myjobs", state.Options{
		Timeout:   state.TimeoutMyJobs,
		LightIdle: func() bool { st := vs.get(); return st.notify && st.hasJobs },
	}, func(ctx context.Context) (any, error) {
		jobs, err := src.MyJobs(ctx)
		if err == nil {
			parts := state.PartitionsOfPending(jobs)
			prev := vs.get().pendingParts
			running := runningToSample(jobs)
			cur := vs.get()
			gpus := state.MonitoredRunningOwn(jobs, src.Cmd.User, time.Now(), cur.own, cur.holders)
			arrays := runningArrayTasks(jobs)
			if st := vs.get(); st.gpuStat && state.HasGPU(gpus) && !state.HasGPU(st.gpuRunning) {
				defer s.Refresh("mystats") // the first GPU jobs are sampled at once
			}
			if st := vs.get(); len(arrays) > 0 && !slices.Equal(arrays, st.ownAsked) {
				defer s.Refresh("arrayown") // new running tasks are looked up at once
			}
			vs.set(func(v *viewState) {
				v.pendingParts, v.running, v.hasJobs = parts, running, len(jobs) > 0
				v.gpuRunning, v.arrayTasks, v.myJobs = gpus, arrays, jobs
				if v.detailID != "" {
					found := false
					for _, j := range jobs {
						if j.ID.Raw == v.detailID && j.OwnedBy(src.Cmd.User) {
							found = true
							break
						}
					}
					if !found {
						v.detailID, v.detailVerify = "", false
					}
				}
			})
			// Sources gated on pending jobs start as soon as there are some.
			if len(parts) > 0 && !slices.Equal(prev, parts) {
				s.Refresh("queuerank", "sprio")
			}
		}
		return jobs, err
	})
	// Own job numbers of running array tasks, so they join the cluster's
	// allocations and monitoring; only while some run.
	add("arrayown", state.Options{
		Timeout: state.TimeoutQueueRank, Tabs: []string{model.TabJobs, model.TabQueue}, HiddenMin: hiddenGPU,
		Active: func() bool {
			st := vs.get()
			retry := !st.ownFailed.IsZero() && time.Since(st.ownFailed) > ownRetry
			return len(st.arrayTasks) > 0 && (retry || !slices.Equal(st.arrayTasks, st.ownAsked))
		},
	}, func(ctx context.Context) (any, error) {
		asked := vs.get().arrayTasks
		own, err := src.ArrayOwn(ctx)
		if err != nil {
			vs.set(func(v *viewState) { v.ownAsked, v.ownFailed = asked, time.Now() })
			return own, err
		}
		// No refresh of myjobs from here: short tasks would make the two loop.
		vs.set(func(v *viewState) {
			v.own, v.ownAsked, v.ownFailed = own, asked, time.Time{}
			v.gpuRunning = state.MonitoredRunningOwn(v.myJobs, src.Cmd.User, time.Now(), own, v.holders)
		})
		return own, nil
	})
	// Everyone's jobs: only while the Queue tab is open, and every minute
	// at most on large clusters.
	var allLarge bool
	var allMu sync.Mutex
	s.Add(state.Func{N: "alljobs", I: func() time.Duration {
		allMu.Lock()
		defer allMu.Unlock()
		if allLarge {
			return max(iv.Get("alljobs"), time.Minute)
		}
		return iv.Get("alljobs")
	}, Fn: func(ctx context.Context) (any, error) {
		jobs, err := src.AllJobs(ctx)
		if err == nil {
			pending := state.PendingJobs(jobs)
			vs.set(func(v *viewState) { v.fromAll, v.fromAllAt = pending, time.Now() })
		}
		allMu.Lock()
		allLarge = len(jobs) > state.LargeCluster
		allMu.Unlock()
		return jobs, err
	}}, state.Options{Timeout: state.TimeoutCluster, Tabs: []string{model.TabQueue}, OnlyVisible: true})
	var large bool
	var mu sync.Mutex
	s.Add(state.Func{N: "cluster", I: func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		if large {
			return max(iv.Get("cluster"), time.Minute)
		}
		return iv.Get("cluster")
	}, Fn: func(ctx context.Context) (any, error) {
		d, err := src.Cluster(ctx, nil)
		if err == nil {
			holders := state.GPUHolders(d.Jobs)
			if !maps.Equal(holders, vs.get().holders) {
				vs.set(func(v *viewState) { v.holders = holders })
			}
		}
		mu.Lock()
		large = len(d.Jobs) > state.LargeCluster
		mu.Unlock()
		return d, err
	}}, state.Options{Timeout: state.TimeoutCluster, Tabs: []string{model.TabOverview, model.TabNodes}, HiddenMin: 2 * time.Minute})
	// Ranks show on Overview and Jobs; elsewhere they refresh every 5 minutes.
	add("queuerank", state.Options{
		Timeout: state.TimeoutQueueRank, Tabs: []string{model.TabOverview, model.TabJobs}, HiddenMin: 5 * time.Minute,
		Active: func() bool { return len(vs.get().pendingParts) > 0 },
	},
		func(ctx context.Context) (any, error) {
			st := vs.get()
			if time.Since(st.fromAllAt) < time.Minute {
				// Everyone's jobs are fresh: rank from them, no query.
				return state.PendingIn(st.fromAll, st.pendingParts), nil
			}
			vs.set(func(v *viewState) { v.fromAll = nil }) // stale: let it go
			return src.QueueRank(ctx, st.pendingParts)
		})
	// Nodes show on Overview and Nodes; elsewhere they only feed the
	// node-down alert, which can wait two minutes.
	add("nodes", state.Options{
		Timeout: state.TimeoutNodes, Tabs: []string{model.TabOverview, model.TabNodes}, HiddenMin: 2 * time.Minute,
	}, func(ctx context.Context) (any, error) { return src.Nodes(ctx) })
	add("partitions", state.Options{Timeout: state.TimeoutPartitions}, func(ctx context.Context) (any, error) { return src.Partitions(ctx) })
	add("reservations", state.Options{Timeout: state.TimeoutPartitions}, func(ctx context.Context) (any, error) { return src.Reservations(ctx) })
	add("groups", state.Options{Timeout: state.TimeoutPartitions, Once: true}, func(ctx context.Context) (any, error) { return src.Groups(ctx) })
	// Scheduler health: only while its optional tab is on screen.
	add("sdiag", state.Options{Timeout: state.TimeoutPartitions, Tabs: []string{model.TabScheduler}, OnlyVisible: true},
		func(ctx context.Context) (any, error) { return src.Sdiag(ctx) })
	add("jobdetail", state.Options{Timeout: state.TimeoutDetail, Tabs: []string{model.TabJobs, model.TabQueue}, OnlyVisible: true, Active: func() bool { return vs.get().detailID != "" }},
		func(ctx context.Context) (any, error) {
			return vs.collectDetail(ctx, src, caps.HasSstat && !site.NoUsageGather())
		})
	if caps.HasSacct {
		add("history", state.Options{Timeout: state.TimeoutHistory, Tabs: []string{model.TabUsage}, HiddenMin: 30 * time.Minute},
			func(ctx context.Context) (any, error) {
				days := vs.get().historyDays
				if days == 0 {
					days = 7
				}
				h, err := src.History(ctx, days)
				if err == nil && gpu != nil {
					finished := state.MonitoredFinished(h.Jobs)
					vs.set(func(v *viewState) { v.gpuFinished = finished })
				}
				return h, err
			})
	}
	if caps.HasSacct && !site.AccountingOff() {
		// Limits change rarely: read them only while the Usage tab is open.
		add("limits", state.Options{Timeout: state.TimeoutLimits, Tabs: []string{model.TabUsage}, OnlyVisible: true},
			func(ctx context.Context) (any, error) { return src.Limits(ctx) })
	}
	if caps.HasSstat && !site.NoUsageGather() {
		// Live use of running jobs, for the idle-job warning and, where
		// accounting records GPU use, the Jobs tab's GPU column: one sstat
		// call per StatBatch jobs, only when there are such jobs. GPU jobs
		// are sampled every minute while Jobs is open.
		s.Add(state.Func{N: "mystats", I: func() time.Duration {
			if st := vs.get(); st.gpuStat && state.HasGPU(st.gpuRunning) {
				return min(iv.Get("gpuuse"), iv.Get("mystats"))
			}
			return iv.Get("mystats")
		}, Fn: func(ctx context.Context) (any, error) { st := vs.get(); return src.MyStats(ctx, statIDs(&st)) }}, state.Options{
			Timeout: state.TimeoutStats, Tabs: []string{model.TabJobs}, HiddenMin: hiddenGPU,
			Active: func() bool { st := vs.get(); return statIDs(&st) != nil },
		})
	}
	if gpu != nil {
		// GPU use from monitoring: no Slurm calls, one query batch a minute
		// while Jobs or Usage is open.
		add("gpuuse", state.Options{
			Timeout: 2 * time.Minute, Tabs: []string{model.TabJobs, model.TabUsage}, HiddenMin: hiddenGPU,
			Active: func() bool { st := vs.get(); return len(st.gpuRunning)+len(st.gpuFinished) > 0 },
		}, func(ctx context.Context) (any, error) {
			st := vs.get()
			return gpu.Collect(ctx, st.gpuRunning, st.gpuFinished)
		})
	}
	if caps.HasSshare {
		add("fairshare", state.Options{Timeout: state.TimeoutFairshare}, func(ctx context.Context) (any, error) { return src.Fairshare(ctx) })
	}
	if caps.HasSprio {
		add("sprio", state.Options{
			Timeout: state.TimeoutFairshare, Tabs: []string{model.TabJobs}, HiddenMin: 10 * time.Minute,
			Active: func() bool { return len(vs.get().pendingParts) > 0 },
		},
			func(ctx context.Context) (any, error) { return src.Priorities(ctx) })
	}
	if storageFn != nil {
		add("storage", state.Options{Timeout: 2 * time.Minute}, func(ctx context.Context) (any, error) { return storageFn(ctx) })
	}
}

// asciiLocale reports a non-UTF-8 locale to enable plain symbols.
func asciiLocale(getenv func(string) string) bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := getenv(k); v != "" {
			v = strings.ToLower(v)
			return !strings.Contains(v, "utf-8") && !strings.Contains(v, "utf8")
		}
	}
	return false
}

// isTerminal reports whether v is a character device (a terminal).
func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// runDashboard starts the TUI.
func (a *app) runDashboard(ctx context.Context) error {
	if !isTerminal(a.env.Stdin) || !isTerminal(a.env.Stdout) {
		return usageError{fmt.Errorf("the dashboard needs an interactive terminal; for scripts use sdash status, jobs or nodes (with --json)")}
	}
	cfg := a.loadConfig()
	clock := state.RealClock{}
	isDemo := a.sim != nil
	rt, err := a.slurmRuntime(ctx)
	if err != nil {
		return err
	}
	check := a.quotas(rt.cfg, rt.sources.Cmd.User)
	rt.store.Trends = a.openTrends(isDemo)
	storageFn := func(ctx context.Context) ([]model.Quota, error) {
		q := check(ctx)
		a.recordTrends(rt.store.Trends, q)
		return q, nil
	}

	sched := state.NewScheduler(clock, uint64(time.Now().UnixNano()))
	live := state.NewIntervals(intervalMap(cfg.Intervals()))
	sched.SetManual(cfg.Intervals().Manual)
	var gpu *state.GPUCollector
	if !isDemo {
		gpu = a.gpuCollector(cfg, rt.store)
	}
	vs := &viewState{
		historyDays: 7, warnWaste: cfg.WarnWaste, notify: cfg.Notify || cfg.NotifyCommand != "",
		gpuStat: rt.store.GPUBackend == state.GPUFromAccounting,
	}
	addCollectors(sched, rt.sources, rt.store.Site, live, vs, storageFn, gpu)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sched.Start(runCtx)

	var history func() []execx.CallRecord
	if h, ok := rt.runner.(interface{ History() []execx.CallRecord }); ok {
		history = h.History
	}
	opt := ui.Options{
		Config: cfg, Store: rt.store, Scheduler: sched, Runner: rt.runner, Sources: rt.sources,
		History: history, Warnings: rt.sources.WarningCounts,
		ASCII: asciiLocale(a.env.Getenv), NoColor: a.env.Getenv("NO_COLOR") != "", Demo: isDemo,
		StateDir: a.stateDir(isDemo), CacheDir: a.paths.CacheDir, Log: a.log, Now: time.Now,
		Interval: live.Get, OnViewState: vs.onViewState, Getenv: a.env.Getenv, LogFS: a.logFS(),
		OnConfig: func(c config.Config) {
			vs.set(func(v *viewState) {
				v.warnWaste, v.notify = c.WarnWaste, c.Notify || c.NotifyCommand != ""
			})
			sched.Nudge()
		},
		ApplyRefresh: func(iv config.Intervals) {
			live.Set(intervalMap(iv))
			sched.SetManual(iv.Manual)
			sched.Nudge()
		},
	}
	if !isDemo {
		opt.ConfigPath, opt.ConfigLayers = a.configPath(), a.configLayers()
	}
	opt.ShellEnv = a.profileEnv()
	if isDemo {
		opt.DuRunner, opt.HasIonice = rt.runner, true
	} else {
		opt.DuRunner = execx.NewReal(execx.Options{Logger: a.log, MaxConcurrent: 1, DefaultTimeout: storage.DuTimeout})
		_, err := execx.LookPath("ionice")
		opt.HasIonice = err == nil
	}
	if hook := cfg.NotifyCommand; hook != "" && !isDemo {
		hr := execx.NewReal(execx.Options{Logger: a.log, MaxConcurrent: 1, DefaultTimeout: notify.HookTimeout, BaseEnv: a.profileEnv()})
		opt.Hook = func(e notify.Event) error { return notify.RunHook(runCtx, hr, hook, e) }
	}
	if !isDemo {
		opt.Doctor = func() string {
			checks, _ := a.doctor(runCtx)
			var b strings.Builder
			_ = renderChecks(&b, checks)
			return strings.TrimRight(b.String(), "\n")
		}
	}
	err = ui.Run(runCtx, opt)
	var crash *ui.CrashError
	if errors.As(err, &crash) {
		_, _ = fmt.Fprintf(a.env.Stderr, "%v\nPlease attach it to a bug report.\n", err)
		return errSilent
	}
	return err
}

// stateDir is where the UI keeps its state; demo mode keeps none.
func (a *app) stateDir(isDemo bool) string {
	if isDemo || a.pathsErr != nil {
		return ""
	}
	return a.paths.StateDir
}

// openTrends loads the storage history: from the state directory, or a made
// up one in demo mode. It is never a reason to fail.
func (a *app) openTrends(isDemo bool) *insights.Log {
	now := a.clock()
	if isDemo && a.sim != nil {
		return insights.New(a.sim.TrendSamples(now), now)
	}
	if dir := a.stateDir(isDemo); dir != "" {
		return insights.Open(filepath.Join(dir, insights.FileName), now)
	}
	return insights.Open("", now)
}

// recordTrends adds a reading of every location to the history and keeps it
// in the state directory.
func (a *app) recordTrends(l *insights.Log, quotas []model.Quota) {
	if err := l.Persist(l.Add(quotas, a.clock())); err != nil {
		a.log.Warn("storage history not saved", "err", err)
	}
}

// statAge is the minimum runtime before a job is sampled for the idle-job warning.
const statAge = 25 * time.Minute

// maxSampled bounds how many jobs the idle-job warning samples.
const maxSampled = 3 * state.StatBatch

// ownRetry is how soon a failed array-number read is tried again.
const ownRetry = 5 * time.Minute

// statIDs are the jobs mystats samples, at most maxSampled: the ones the
// idle-job warning judges, and running GPU jobs when accounting records GPU
// use (gpuStat); nil for none.
func statIDs(st *viewState) []string {
	var ids []string
	if st.warnWaste {
		ids = append(ids, st.running...)
	}
	if st.gpuStat {
		task := map[string]bool{} // sstat is not asked about array tasks
		for _, o := range st.own {
			task[o] = true
		}
		for _, j := range st.gpuRunning {
			if j.GPU && !task[j.ID] && !slices.Contains(ids, j.ID) {
				ids = append(ids, j.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ids[:min(len(ids), maxSampled)]
}

// runningArrayTasks lists the IDs of the running array tasks, sorted.
func runningArrayTasks(jobs []model.Job) []string {
	var ids []string
	for _, j := range jobs {
		if j.State == model.StateRunning && j.ID.IsArray() && !strings.HasPrefix(j.ID.TaskSpec, "[") {
			ids = append(ids, j.ID.Raw)
		}
	}
	slices.Sort(ids)
	return ids
}

// arrayOwn is the own numbers of running array tasks for a one-shot command.
func (rt *slurmRuntime) arrayOwn(ctx context.Context, jobs []model.Job) map[string]string {
	if len(runningArrayTasks(jobs)) == 0 {
		return nil
	}
	own, err := rt.sources.ArrayOwn(ctx)
	rt.fail("arrayown", err)
	return own
}

// runningToSample lists the user's plain running jobs old enough to judge,
// longest running first.
func runningToSample(jobs []model.Job) []string {
	var old []model.Job
	for _, j := range jobs {
		if j.State == model.StateRunning && j.TimeUsed >= statAge && j.ID.IsPlain() {
			old = append(old, j)
		}
	}
	slices.SortStableFunc(old, func(a, b model.Job) int { return cmp.Compare(b.TimeUsed, a.TimeUsed) })
	ids := make([]string, 0, min(len(old), maxSampled))
	for _, j := range old[:min(len(old), maxSampled)] {
		ids = append(ids, j.ID.Raw)
	}
	return ids
}
