package worker

// x32Probe: arm64 has no second call table.
func x32Probe(raw func(nr uintptr, args ...uintptr) string) string { return "n/a" }
