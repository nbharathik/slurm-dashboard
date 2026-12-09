package parse

import "testing"

func TestGPUAccounting(t *testing.T) {
	const tres = "AccountingStorageTRES = cpu,mem,gres/gpu,gres/gpumem,gres/gpuutil\n"
	for _, tc := range []struct {
		name, conf string
		want       bool
	}{
		{"recorded", "ClusterName = c\nAccountingStorageType = accounting_storage/slurmdbd\nJobAcctGatherType = jobacct_gather/cgroup\n" + tres, true},
		{"unknown settings still count", "ClusterName = c\n" + tres, true},
		{"no gpuutil", "ClusterName = c\nAccountingStorageTRES = cpu,mem,gres/gpu\n", false},
		{"accounting off", "ClusterName = c\nAccountingStorageType = accounting_storage/none\n" + tres, false},
		{"no usage gathered", "ClusterName = c\nJobAcctGatherType = jobacct_gather/none\n" + tres, false},
	} {
		c, err := ClusterConfig([]byte(tc.conf))
		if err != nil || c.GPUAccounting() != tc.want {
			t.Errorf("%s: GPUAccounting = %v, want %v (%v)", tc.name, c.GPUAccounting(), tc.want, err)
		}
	}
}
