package cli

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/nbharathik/slurm-dashboard/internal/config"
	"github.com/nbharathik/slurm-dashboard/internal/model"
	"github.com/nbharathik/slurm-dashboard/internal/slurm/parse"
	"github.com/nbharathik/slurm-dashboard/internal/state"
)

func TestGPUUseCheck(t *testing.T) {
	_, st, d, _ := gpuUseCheck(config.Utilisation{PrometheusURL: "https://mon.example.org"}, parse.ClusterInfo{})
	if st != checkOK || strings.Contains(d, "mon.example.org") {
		t.Errorf("monitoring line: %s %q", st, d)
	}
	_, st, _, _ = gpuUseCheck(config.Utilisation{PrometheusURL: "https://m", CAFile: "/nonexistent/ca.pem"}, parse.ClusterInfo{})
	if st != checkWarn {
		t.Errorf("missing ca_file: %s", st)
	}
	_, st, d, _ = gpuUseCheck(config.Utilisation{}, parse.ClusterInfo{})
	if st != checkInfo || !strings.Contains(d, "not recorded") {
		t.Errorf("no source: %s %q", st, d)
	}
}

// The header names the source the figures came from: failed monitoring
// with nothing to show falls back to accounting, or to none.
func TestGPUSourceUsed(t *testing.T) {
	failed := errors.New("monitoring at mon: connection refused")
	some := state.GPUData{Live: map[string]model.GPUUse{"1": model.UnknownGPUUse()}}
	for _, tc := range []struct {
		name     string
		backend  string
		acct     bool
		data     state.GPUData
		err      error
		want     string
		fellBack bool
	}{
		{"monitoring", state.GPUFromMonitoring, true, some, nil, state.GPUFromMonitoring, false},
		{"partial", state.GPUFromMonitoring, true, some, &state.PartialError{Err: failed}, state.GPUFromMonitoring, false},
		{"failed, accounting on", state.GPUFromMonitoring, true, state.GPUData{}, failed, state.GPUFromAccounting, true},
		{"failed, nothing else", state.GPUFromMonitoring, false, state.GPUData{}, failed, "none", true},
		{"accounting", state.GPUFromAccounting, true, state.GPUData{}, nil, state.GPUFromAccounting, false},
		{"nothing", "", false, state.GPUData{}, nil, "none", false},
	} {
		got, fell := gpuSourceUsed(tc.backend, tc.acct, tc.data, tc.err)
		if got != tc.want || fell != tc.fellBack {
			t.Errorf("%s: %q %v, want %q %v", tc.name, got, fell, tc.want, tc.fellBack)
		}
	}
	var b strings.Builder
	if err := renderUtilisation(&b, utilDoc{Source: state.GPUFromAccounting, MonitoringFailed: true}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "GPU use from Slurm accounting") || !strings.Contains(b.String(), "monitoring failed") {
		t.Errorf("header:\n%s", b.String())
	}
}

// A monitoring setup that cannot start says why, instead of going quiet.
func TestBrokenCAFileReported(t *testing.T) {
	cfg := config.Default()
	cfg.Utilisation.PrometheusURL = "https://mon.example.org:9090"
	cfg.Utilisation.CAFile = "/nonexistent/ca.pem"
	a := app{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	st := &state.Store{GPUBackend: state.GPUFromAccounting}
	if a.gpuCollector(cfg, st) != nil {
		t.Fatal("collector with an unreadable CA file")
	}
	if st.GPUSetupErr == nil || !strings.Contains(st.GPUSetupErr.Error(), "ca_file") || st.GPUBackend != state.GPUFromAccounting {
		t.Errorf("setup error %v, backend %q", st.GPUSetupErr, st.GPUBackend)
	}
}

// Monitoring belongs to the home cluster: another profile's job numbers
// would match other people's jobs there, and the demo never leaves the machine.
func TestMonitoringOnlyForHomeCluster(t *testing.T) {
	cfg := config.Default()
	cfg.Utilisation.PrometheusURL = "https://mon.example.org:9090"
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name string
		a    app
		want bool
	}{
		{"home", app{log: quiet}, true},
		{"profile", app{log: quiet, profile: "beta"}, false},
		{"demo", app{log: quiet, demoName: "default"}, false},
	} {
		st := &state.Store{}
		got := tc.a.gpuCollector(cfg, st) != nil
		if got != tc.want || (st.GPUBackend == state.GPUFromMonitoring) != tc.want {
			t.Errorf("%s: collector %v, backend %q", tc.name, got, st.GPUBackend)
		}
	}
}
