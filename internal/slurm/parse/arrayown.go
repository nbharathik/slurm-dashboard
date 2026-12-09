package parse

import (
	"strings"

	"github.com/nbharathik/slurm-dashboard/internal/model"
)

// ArrayOwn parses
//
//	squeue -h -t RUNNING -O "JobID:48,ArrayJobID:48,ArrayTaskID:48"
//
// into each running array task's own job number, keyed by the ID the jobs
// query prints ("13_1"). Rows that are not array tasks are skipped.
func ArrayOwn(raw []byte) (ids map[string]string, warns []model.ParseWarning) {
	w := &warnings{source: "arrayown"}
	defer func() { warns = w.list }()
	defer w.recover()

	ids = map[string]string{}
	lines(raw, w, func(n int, line string) {
		f := cleanFields(strings.Fields(line))
		if len(f) != 3 {
			w.add(n, line, "expected 3 fields, got %d", len(f))
			return
		}
		if model.IsPlainJobID(f[0]) && model.IsPlainJobID(f[1]) && model.IsPlainJobID(f[2]) { // "N/A" for a plain job
			ids[f[1]+"_"+f[2]] = own(f[0])
		}
	})
	return ids, w.list
}
