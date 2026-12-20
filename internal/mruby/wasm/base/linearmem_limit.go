package base

// The bounds of the linear memory's reservation (see linearmem_guard.go).
const (
	// linearMemoryLimit is the most bytes the linear memory may grow to.
	linearMemoryLimit uint64 = 4294967296
	// linearMemoryGuard is how far the reservation runs past the limit.
	linearMemoryGuard uint64 = 4295032832
)

// GuardedLinearMemory is guardedLinearMemory for the module's other packages.
const GuardedLinearMemory = guardedLinearMemory
