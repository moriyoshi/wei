package check

import (
	"context"
	"errors"
	"os"
	"time"
)

// The caller owns the writing end of stdin. EOF releases the foreground
// command even when the tray app exits without running its shutdown code.
func supervise(ctx context.Context, ready chan struct{}, run func(in, out *os.File) error) error {
	in, release, err := os.Pipe()
	if err != nil {
		return err
	}
	defer release.Close()
	status, out, err := os.Pipe()
	if err != nil {
		in.Close()
		return err
	}

	for _, parent := range []*os.File{release, status} {
		if err := private(parent); err != nil {
			in.Close()
			out.Close()
			status.Close()
			return err
		}
	}
	exited := make(chan error, 1)
	go func() {
		defer in.Close()
		defer out.Close()
		exited <- run(in, out)
	}()
	marker := make(chan bool, 1)
	go func() {
		defer status.Close()
		var b [1]byte
		n, _ := status.Read(b[:])
		marker <- n == 1 && b[0] == 'R'
	}()
	timeout := time.NewTimer(210 * time.Second)
	defer timeout.Stop()
	var reason error
wait:
	for {
		select {
		case ok := <-marker:
			if !ok {
				reason = errors.New("WSL did not signal readiness")
				break wait
			}
			close(ready)
			timeout.Stop()
		case <-timeout.C:
			reason = errors.New("the startup of Incus timed out")
			break wait
		case <-ctx.Done():
			break wait
		case err := <-exited:
			if err != nil {
				return err
			}
			return errors.New("WSL session ended")
		}
	}
	// Never terminate a distribution or restart after an external stop.
	// Bound tray shutdown even if WslLaunch itself is still waiting for boot.
	release.Close()
	select {
	case err := <-exited:
		if err != nil {
			return err
		}
	case <-time.After(3 * time.Second):
		if reason == nil {
			return errors.New("WSL session did not exit within three seconds")
		}
	}
	return reason
}
