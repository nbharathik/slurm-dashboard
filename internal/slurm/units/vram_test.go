package units

import "testing"

func TestVRAMGiB(t *testing.T) {
	for in, want := range map[string]float64{
		"nvidia_h200_nvl": 140.4,
		"h200":            140.4,
		"nvidia_rtx_pro_6000_blackwell_server_edition": 95.6,
		"nvidia_h100_80gb_hbm3":                        79.6,
		"h100_nvl":                                     93.6,
		"a100-sxm4-80gb":                               79.3,
		"a100-pcie-40gb":                               39.4,
		"v100-sxm2-32gb":                               31.7,
		"1g.16gb":                                      16,
		"nvidia_h200_1g.33gb":                          33,
		"l4":                                           22,
		"l40s":                                         44.4,
	} {
		if got, ok := VRAMGiB(in, nil); !ok || got != want {
			t.Errorf("VRAMGiB(%q) = %v %v, want %v", in, got, ok, want)
		}
	}
	// a100, v100 and MI250X come in more than one size.
	for _, in := range []string{"", "rtx", "mystery_gpu", "a100", "nvidia_a100", "v100", "mi250x"} {
		if got, ok := VRAMGiB(in, nil); ok {
			t.Errorf("VRAMGiB(%q) = %v, want unknown", in, got)
		}
	}
	if got, _ := VRAMGiB("rtx", map[string]float64{"RTX": 24}); got != 24 {
		t.Errorf("override by type = %v", got)
	}
	if got, _ := VRAMGiB("nvidia_h200_nvl", map[string]float64{"H200 NVL": 141}); got != 141 {
		t.Errorf("override by display name = %v", got)
	}
	for range 20 {
		if got, _ := VRAMGiB("rtx", map[string]float64{"RTX": 24, "rtx": 48, "Rtx": 12}); got != 48 {
			t.Fatalf("exact key first, got %v", got)
		}
		if got, _ := VRAMGiB("rtx", map[string]float64{"RTX": 24, "Rtx": 12}); got != 24 {
			t.Fatalf("then the first key in sorted order, got %v", got)
		}
	}
	if !IsMIG("1g.33gb") || !IsMIG("nvidia_h200_2g.35gb") || IsMIG("h200") {
		t.Error("IsMIG")
	}
}
