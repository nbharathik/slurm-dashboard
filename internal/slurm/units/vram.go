package units

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// vramTable is memory per GPU in GiB, as nvidia-smi reports it, by display
// name prefix; the first match wins, so longer names come first.
var vramTable = []struct {
	prefix string
	gib    float64
}{
	{"RTX PRO 6000 BW", 95.6},
	{"RTX 6000 Ada", 47.5},
	{"RTX A6000", 47.5},
	{"GH200", 94.5},
	{"B200", 178.4},
	{"H200", 140.4},
	{"H100 NVL", 93.6},
	{"H100", 79.6},
	{"A100 80GB", 79.3},
	{"A100 40GB", 39.4},
	{"L40S", 44.4},
	{"L40", 44.4},
	{"L4", 22.0},
	{"A40", 44.4},
	{"A30", 23.5},
	{"A10", 22.0},
	{"V100 32GB", 31.7},
	{"V100 16GB", 15.8},
	{"T4", 14.6},
	{"MI300X", 192},
	// A100, V100 and MI250X without a size come in more than one: unknown.
}

var migMemory = regexp.MustCompile(`(?i)\d+g\.(\d+)gb`)

// VRAMGiB is the memory of one GPU of a Slurm GPU type in GiB. overrides
// (keyed by the Slurm type or its display name, any case) win.
func VRAMGiB(gpuType string, overrides map[string]float64) (float64, bool) {
	gpuType = strings.TrimSpace(gpuType)
	if gpuType == "" {
		return 0, false
	}
	name := GPUDisplayName(gpuType, nil)
	if v := overrides[gpuType]; v > 0 {
		return v, true
	}
	for _, k := range slices.Sorted(maps.Keys(overrides)) {
		if v := overrides[k]; v > 0 && (strings.EqualFold(k, gpuType) || strings.EqualFold(k, name)) {
			return v, true
		}
	}
	if m := migMemory.FindStringSubmatch(gpuType); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return float64(n), true
		}
	}
	for _, e := range vramTable {
		if name == e.prefix || strings.HasPrefix(name, e.prefix+" ") {
			return e.gib, true
		}
	}
	return 0, false
}
