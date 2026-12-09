package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func layerFiles(t *testing.T, site, user string) []string {
	t.Helper()
	dir := t.TempDir()
	var out []string
	for name, body := range map[string]string{"1site.toml": site, "2user.toml": user} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	if out[0] > out[1] {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

func TestTLSStaysWithItsURL(t *testing.T) {
	paths := layerFiles(t,
		"[utilisation]\nprometheus_url = \"https://site.example.org\"\ninsecure_tls = true\nca_file = \"/etc/site.pem\"\n",
		"[utilisation]\nprometheus_url = \"https://mine.example.org\"\n")
	cfg, _, _ := LoadLayers(paths, testEnv)
	u := cfg.Utilisation
	if u.PrometheusURL != "https://mine.example.org" || u.InsecureTLS || u.CAFile != "" {
		t.Fatalf("site TLS settings applied to the user's URL: %+v", u)
	}
}

func TestMergeFoldsKeyCase(t *testing.T) {
	paths := layerFiles(t, "theme = \"dark\"\n[utilisation.vram_gib]\na100 = 40\n", "Theme = \"light\"\n[utilisation.vram_gib]\nA100 = 80\n")
	cfg, _, _ := LoadLayers(paths, testEnv)
	if cfg.Theme != "light" {
		t.Errorf("user Theme lost: %q", cfg.Theme)
	}
	if len(cfg.Utilisation.VRAMGiB) != 1 {
		t.Errorf("case variants kept apart: %v", cfg.Utilisation.VRAMGiB)
	}
}

func TestStoragePairCheckedMerged(t *testing.T) {
	paths := layerFiles(t, "storage_crit = 99\n", "storage_warn = 98\n")
	cfg, issues, _ := LoadLayers(paths, testEnv)
	if cfg.StorageWarn != 98 || cfg.StorageCrit != 99 || len(issues) != 0 {
		t.Errorf("valid pair rejected: %d %d %v", cfg.StorageWarn, cfg.StorageCrit, issues)
	}
	paths = layerFiles(t, "storage_warn = 95\n", "storage_crit = 93\n")
	_, issues, _ = LoadLayers(paths, testEnv)
	if len(issues) != 1 || issues[0].Key != "storage_warn" {
		t.Errorf("merged conflict not reported: %v", issues)
	}
}

func TestBadPartitionKeepsTheRest(t *testing.T) {
	paths := layerFiles(t, "", "hide_partitions = [\"login\", \"batch*\"]\n")
	cfg, _, _ := LoadLayers(paths, testEnv)
	if len(cfg.HidePartitions) != 1 || cfg.HidePartitions[0] != "login" {
		t.Errorf("hide_partitions: %v", cfg.HidePartitions)
	}
}

func TestSetInSkipsDroppedValues(t *testing.T) {
	paths := layerFiles(t, "refresh = \"slow\"\n", "refresh = \"turbo\"\n")
	if got := SetIn(paths)["refresh"]; got != paths[0] {
		t.Errorf("origin %q, want the site file", got)
	}
}

func TestDefaultFileListsMonitoringKeys(t *testing.T) {
	typ := reflect.TypeOf(Utilisation{})
	for i := range typ.NumField() {
		tag := strings.Split(typ.Field(i).Tag.Get("toml"), ",")[0]
		if tag != "" && !strings.Contains(string(defaultFile), tag) {
			t.Errorf("default.toml lacks %s", tag)
		}
	}
}

func TestMonitoringValues(t *testing.T) {
	for name, body := range map[string]string{
		"fragment":  "[utilisation]\nprometheus_url = \"https://mon.example.org:9090/#\"\n",
		"keyword":   "[utilisation]\nmem_metric = \"offset\"\n",
		"reserved":  "[utilisation]\njob_label = \"__name__\"\n",
		"nan vram":  "[utilisation.vram_gib]\nA100 = nan\n",
		"inf vram":  "[utilisation.vram_gib]\nA100 = inf\n",
		"neg vram":  "[utilisation.vram_gib]\nA100 = -1\n",
		"zero vram": "[utilisation.vram_gib]\nA100 = 0\n",
		"match":     "[utilisation]\nmatch = \"cluster}\"\n",
	} {
		cfg, issues := Parse([]byte(body), testEnv)
		if len(issues) == 0 {
			t.Errorf("%s: no issue", name)
		}
		if cfg.Utilisation.PrometheusURL != "" || len(cfg.Utilisation.VRAMGiB) != 0 || cfg.Utilisation.MemMetric == "offset" || cfg.Utilisation.JobLabel == "__name__" {
			t.Errorf("%s: value kept: %+v", name, cfg.Utilisation)
		}
	}
}
