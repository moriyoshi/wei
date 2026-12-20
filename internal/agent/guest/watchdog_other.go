//go:build !windows

package guest

import "context"

// defaultIncusAgentControl: nothing on a system where Incus's agent is not
// affected (the watchdog is off unless a test supplies a restarter).
func defaultIncusAgentControl() (func(context.Context) error, func() (string, error)) {
	return nil, nil
}
