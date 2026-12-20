package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A safe swap of the agent's file.
//
// `install` keeps the file it replaces as "<install path>.previous". Once the service runs the new program, install asks it
// for /v1/info over the agent's socket and goes on only when it answers with the hash of the new file, and keeps answering for a
// moment (a program that starts and ends does not pass). When the new program does not answer in time, install puts the
// previous file back, restarts the service onto it, waits for it to answer, and ends with exitRolledBack and a line that says
// why: the host's Ensure turns that into "rolled back" and the daemon holds the machine off. The guest does this itself, so
// it does not depend on the host still being connected (the new agent is what carries the session).
//
// Not covered: a program that answers at install and fails later (at the next boot). The unit's own restart policy is
// what is left for that.

const (
	previousSuffix = ".previous"
	// exitRolledBack is install's exit status when the new agent did not answer and the previous one was put back. The host
	// (internal/agent/host) knows it by this number.
	exitRolledBack = 75
	// healthWait is how long the new agent has to answer, and healthHold how long it has to go on answering.
	healthWait = 25 * time.Second
	healthHold = 3 * time.Second
)

// rolledBackError is what install returns after it put the previous agent back.
type rolledBackError struct{ why error }

func (e *rolledBackError) Error() string {
	return "rolled back to the previous agent: " + e.why.Error()
}
func (e *rolledBackError) Unwrap() error { return e.why }

// installExit is the exit status of install for an error.
func installExit(err error) int {
	var rb *rolledBackError
	if errors.As(err, &rb) {
		return exitRolledBack
	}
	return 1
}

// keepPrevious copies the installed file to the name that rollBack restores from. "" when there is nothing to keep (a first
// install, or the file is the one being installed).
func keepPrevious(installPath string) (string, error) {
	if st, err := os.Stat(installPath); err != nil || !st.Mode().IsRegular() {
		return "", nil
	}
	prev := installPath + previousSuffix
	if err := copyExe(installPath, prev); err != nil {
		return "", fmt.Errorf("keep the previous agent: %w", err)
	}
	return prev, nil
}

// fileSum is the SHA-256 of a file, as the agent reports its own.
func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// askInfo is GET /v1/info on the agent's socket.
func askInfo(socket string) (*api.Info, error) {
	cl := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}}
	resp, err := cl.Get("http://agent" + api.PathInfo)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("the agent answered %s", resp.Status)
	}
	var info api.Info
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return nil, err
	}
	return &info, nil
}

// waitHealthy waits until the agent on the socket reports the program with hash want, and goes on answering with it for hold.
func waitHealthy(socket, want string, wait, hold time.Duration) error {
	deadline := time.Now().Add(wait)
	var last error
	var since time.Time
	for {
		info, err := askInfo(socket)
		switch {
		case err != nil:
			last, since = err, time.Time{}
		case info.ExeSHA256 != want:
			last, since = fmt.Errorf("the agent that answers runs another program (%.12s, not %.12s)", info.ExeSHA256, want), time.Time{}
		case since.IsZero():
			since = time.Now()
		}
		if !since.IsZero() && time.Since(since) >= hold {
			return nil
		}
		if time.Now().After(deadline) {
			if last == nil {
				last = errors.New("it did not go on answering")
			}
			return fmt.Errorf("the new agent did not answer within %s: %w", wait.Truncate(time.Second), last)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// swapSteps are what a system's install does around the swap, so that rollBack is the same everywhere (and tested without a
// service manager).
type swapSteps struct {
	installPath string
	socket      string
	// stop ends the running service so that its file can be replaced (nothing on systems that can replace a running file).
	stop func()
	// restart (re)starts the service onto the file at installPath.
	restart func() error
	wait    time.Duration
	hold    time.Duration
	// undo, for the move from the agent of the name before wei: it stops and removes what this install
	// made and starts the old agent again, which then answers on undoSocket with the program at undoInstallPath.
	undo            func() error
	undoInstallPath string
	undoSocket      string
}

// rollBack puts prev back as the installed file, restarts onto it and waits for it. why is what went wrong with the new one.
func (s swapSteps) rollBack(prev string, why error) error {
	if s.undo != nil {
		if err := s.undo(); err != nil {
			return fmt.Errorf("%w; and the previous agent could not be put back: %v", why, err)
		}
		sum, err := fileSum(s.undoInstallPath)
		if err == nil {
			err = waitHealthy(s.undoSocket, sum, s.wait, 0)
		}
		if err != nil {
			return fmt.Errorf("%w; and the previous agent does not answer either: %v", why, err)
		}
		return &rolledBackError{why: why}
	}
	if prev == "" {
		return why
	}
	if s.stop != nil {
		s.stop()
	}
	if err := os.Rename(prev, s.installPath); err != nil {
		return fmt.Errorf("%w; and the previous agent could not be put back: %v", why, err)
	}
	if err := s.restart(); err != nil {
		return fmt.Errorf("%w; and the previous agent could not be started: %v", why, err)
	}
	sum, err := fileSum(s.installPath)
	if err == nil {
		err = waitHealthy(s.socket, sum, s.wait, 0)
	}
	if err != nil {
		return fmt.Errorf("%w; and the previous agent does not answer either: %v", why, err)
	}
	return &rolledBackError{why: why}
}

// verify is what install does after the service was restarted onto the new file: the program that answers must be the file's
// own, and go on answering for a moment. The caller rolls back on an error.
func (s swapSteps) verify() error {
	sum, err := fileSum(s.installPath)
	if err == nil {
		err = waitHealthy(s.socket, sum, s.wait, s.hold)
	}
	return err
}
