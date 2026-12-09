package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/state"
)

// With monitoring, the job card draws busy time and memory as bars, one
// bar per GPU, and names the GPUs doing nothing; no key press needed.
func TestJobCardGPUFromMonitoring(t *testing.T) {
	f := newScenarioFixture(t, "hetero", 0)
	a := f.app(t, 160, 45, false)
	var id string
	for _, j := range a.st.MyJobs.Data {
		if j.State == model.StateRunning && j.GPUs >= 2 && j.ID.IsPlain() {
			id = j.ID.Raw
			break
		}
	}
	if id == "" {
		t.Fatal("no running multi-GPU job in the hetero demo")
	}
	u := model.UnknownGPUUse()
	u.Util, u.UtilPeak, u.MemMB, u.MemPeakMB, u.At = 0.3, 0.55, 30<<10, 41<<10, f.clock.Now()
	u.Cores, u.CoresPeak, u.RAMMB, u.RAMPeakMB = 3.2, 7.5, 20<<10, 30<<10
	u.GPUs = []model.GPUSample{
		{Node: "h200-01", Index: "0", Util: 0.6, MemMB: 30 << 10},
		{Node: "h200-01", Index: "1", Util: 0, MemMB: 0},
	}
	a.st.GPUBackend = state.GPUFromMonitoring
	a.Update(updateMsg(state.Update{Source: "gpuuse", Data: state.GPUData{Live: map[string]model.GPUUse{id: u}}, At: f.clock.Now()}))
	press(a, "2")
	if got := screen(a); !strings.Contains(got, "GPU USE") {
		t.Errorf("no GPU USE column at full width:\n%s", got)
	}
	a.views[a.tab].(interface{ Open(*viewsContext, string) }).Open(a.ctx, id)
	got := screen(a)
	for _, want := range []string{
		"monitoring", "busy", "30% now, 55% peak", "VRAM", "41.0 of 140 GiB peak", "GPU 1 not used",
		"3.2 now, 7.5 peak of 16 cores", "20G now, 30G peak of",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("card lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "press g") {
		t.Errorf("monitoring data should need no key:\n%s", got)
	}
	golden(t, "gpu-card-monitoring", got)
}

// A GPU whose busy time or memory did not report is unknown, not unused.
func TestEachGPUUnknownNotIdle(t *testing.T) {
	f := newScenarioFixture(t, "hetero", 0)
	a := f.app(t, 160, 45, false)
	var id string
	for _, j := range a.st.MyJobs.Data {
		if j.State == model.StateRunning && j.GPUs >= 2 && j.ID.IsPlain() {
			id = j.ID.Raw
			break
		}
	}
	u := model.UnknownGPUUse()
	u.Util, u.MemMB, u.At = 0.3, 30<<10, f.clock.Now()
	u.GPUs = []model.GPUSample{
		{Node: "h200-01", Index: "0", Util: 0.6, MemMB: 30 << 10},
		{Node: "h200-01", Index: "1", Util: -1, MemMB: 50},
		{Node: "h200-01", Index: "2", Util: 0, MemMB: -1},
	}
	a.st.GPUBackend = state.GPUFromMonitoring
	a.Update(updateMsg(state.Update{Source: "gpuuse", Data: state.GPUData{Live: map[string]model.GPUUse{id: u}}, At: f.clock.Now()}))
	press(a, "2")
	a.views[a.tab].(interface{ Open(*viewsContext, string) }).Open(a.ctx, id)
	got := screen(a)
	if strings.Contains(got, "not used") {
		t.Errorf("unknown GPUs called unused:\n%s", got)
	}
	if !strings.Contains(got, "1 -") {
		t.Errorf("unknown busy time should read -:\n%s", got)
	}
}

// MIG slices report no busy time of their own; the column says so, as the
// card does.
func TestGPUUseColumnMIG(t *testing.T) {
	f := newScenarioFixture(t, "hetero", 0)
	a := f.app(t, 160, 45, false)
	u := model.UnknownGPUUse()
	u.Util, u.MemMB, u.At = 0.2, 12<<10, f.clock.Now()
	a.st.GPUBackend = state.GPUFromMonitoring
	a.Update(updateMsg(state.Update{Source: "gpuuse", Data: state.GPUData{Live: map[string]model.GPUUse{"4102": u}}, At: f.clock.Now()}))
	press(a, "2")
	var line string
	for l := range strings.SplitSeq(screen(a), "\n") {
		if strings.Contains(l, "4102") {
			line = l
		}
	}
	if !strings.Contains(line, "mig01") && !strings.Contains(line, "notebook") || strings.Contains(line, "20%") || !strings.Contains(line, "n/a") {
		t.Errorf("MIG row = %q", line)
	}
}

// Crossing the bar width redraws the cells; drawing never rebuilds the
// view from the store.
func TestUsageResizeDoesNotRefresh(t *testing.T) {
	f := newFixture(t, 0)
	a := f.app(t, 160, 45, false)
	press(a, "5")
	if got := screen(a); !strings.Contains(got, "tokenize") || !strings.Contains(got, "█") {
		t.Fatalf("no bars at 160:\n%s", got)
	}
	a.st.History.Data.Jobs = nil
	a.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	got := screen(a)
	if !strings.Contains(got, "tokenize") || strings.Contains(got, "░") {
		t.Errorf("resize rebuilt the view or kept the bars:\n%s", got)
	}
	a.Update(tea.WindowSizeMsg{Width: 160, Height: 45})
	if got := screen(a); !strings.Contains(got, "█░") {
		t.Errorf("bars not back at 160:\n%s", got)
	}
}

// Monitoring that could not start says why on the card.
func TestCardShowsMonitoringSetupError(t *testing.T) {
	f := newScenarioFixture(t, "hetero", 0)
	a := f.app(t, 160, 45, false)
	a.st.GPUSetupErr = errors.New("ca_file: open /x/ca.pem: no such file or directory")
	press(a, "2")
	a.views[a.tab].(interface{ Open(*viewsContext, string) }).Open(a.ctx, "4101")
	if got := screen(a); !strings.Contains(got, "monitoring not used: ca_file") {
		t.Errorf("card hides the setup error:\n%s", got)
	}
}

// A GPU alert is announced once, like the other job warnings.
func TestGPUAlertAnnounced(t *testing.T) {
	f := newScenarioFixture(t, "hetero", 5*time.Minute)
	f.opt.Config.WarnWaste = true
	a := f.app(t, 160, 45, false)
	var id string
	for _, j := range a.st.MyJobs.Data {
		if j.State == model.StateRunning && j.GPUs > 0 && j.ID.IsPlain() {
			id = j.ID.Raw
			break
		}
	}
	a.st.GPUBackend = state.GPUFromMonitoring
	a.st.WarnWaste = true
	u := model.UnknownGPUUse()
	u.Unused, u.At = true, f.clock.Now()
	cmd := a.applyUpdate(state.Update{Source: "gpuuse", Data: state.GPUData{Live: map[string]model.GPUUse{id: u}}, At: f.clock.Now()})
	if cmd == nil || !strings.Contains(a.flash.text, "has not used its GPU") {
		t.Fatalf("flash = %q", a.flash.text)
	}
	a.flash = flash{}
	a.applyUpdate(state.Update{Source: "gpuuse", Data: state.GPUData{Live: map[string]model.GPUUse{id: u}}, At: f.clock.Now()})
	if a.flash.text != "" {
		t.Errorf("announced twice: %q", a.flash.text)
	}
}

// g groups finished runs by name with bars; enter lists one group's runs.
func TestUsageGroupedByName(t *testing.T) {
	f := newFixture(t, 0)
	a := f.app(t, 160, 45, false)
	press(a, "5")
	if got := screen(a); !strings.Contains(got, "CPU avg") || !strings.Contains(got, "RAM peak") || !strings.Contains(got, "83%") ||
		!strings.Contains(got, "1.9 of 16G") || strings.Contains(got, "/-") {
		t.Fatalf("Usage must say which figure is the average and which the peak:\n%s", got)
	}
	press(a, "g")
	got := screen(a)
	if !strings.Contains(got, "most idle first") || !strings.Contains(got, "train-lora") || !strings.Contains(got, "2 runs") {
		t.Fatalf("not grouped:\n%s", got)
	}
	golden(t, "usage-grouped", got)
	press(a, "down")
	press(a, "enter")
	got = screen(a)
	if !strings.Contains(got, "runs of train-lora") || strings.Contains(got, "most idle first") || strings.Contains(got, "eval-bench") {
		t.Fatalf("enter should list exactly the group's runs:\n%s", got)
	}
	press(a, "esc")
	if got := screen(a); strings.Contains(got, "runs of train-lora") || !strings.Contains(got, "eval-bench") {
		t.Fatalf("esc should leave the group:\n%s", got)
	}
}
