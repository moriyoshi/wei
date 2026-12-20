//go:build windows

package guest

// Windows machines do not take telemetry yet (the daemon says "unsupported"), and have no login scripts of this kind.
// otlpProfileAddr is empty: no receiver is at it, so nothing is written.
const otlpProfileAddr = ""

func otlpProfileOn() error { return nil }
func otlpProfileOff()      {}
