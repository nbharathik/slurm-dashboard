package ui

import "strings"

func viewDepends(view, source string) bool {
	deps := map[string]string{
		"overview": "myjobs alljobs nodes cluster partitions reservations storage fairshare history mystats queuerank groups gpuuse arrayown",
		"jobs":     "myjobs cluster queuerank jobdetail sprio mystats gpuuse history arrayown",
		"queue":    "alljobs jobdetail sprio arrayown",
		"nodes":    "nodes cluster partitions reservations alljobs queuerank",
		"usage":    "history limits fairshare myjobs sprio gpuuse nodes",
		"storage":  "storage",
	}
	return strings.Contains(" "+deps[view]+" ", " "+source+" ")
}
