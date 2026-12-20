// Package desktoplogin requests a one-time link as the distribution's
// default user. The daemon socket still enforces group membership.
package desktoplogin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
)

// Diagnostic messages never contain command output or login links.
type Diagnostic struct{ message string }

func (d Diagnostic) Error() string { return d.message }

type command func(context.Context, ...string) (string, string, error)

func decode(b []byte) string {
	// wsl.exe lists distributions as UTF-16LE on some systems. Commands
	// running in Linux normally write UTF-8.
	if len(b) >= 2 && (bytes.Contains(b, []byte{0}) || b[0] == 0xff && b[1] == 0xfe) {
		u := make([]uint16, 0, len(b)/2)
		for len(b) >= 2 {
			u = append(u, uint16(b[0])|uint16(b[1])<<8)
			b = b[2:]
		}
		return strings.TrimPrefix(string(utf16.Decode(u)), "\ufeff")
	}
	return strings.TrimPrefix(string(b), "\ufeff")
}

func known(output string) []string {
	var names []string
	for _, line := range strings.Split(output, "\n") {
		name := strings.ToLower(strings.TrimSpace(line))
		if name == "wei" || name == "incus-provision-dev" {
			names = append(names, name)
		}
	}
	return names
}

func selectName(ctx context.Context, run command) (string, error) {
	list, _, err := run(ctx, "--list", "--quiet")
	if err != nil {
		return "", Diagnostic{"Cannot list distributions. Check wsl --list --verbose in PowerShell or enter the distribution name."}
	}
	names := known(list)
	if len(names) > 1 {
		running, _, err := run(ctx, "--list", "--running", "--quiet")
		if active := known(running); err == nil && len(active) == 1 {
			return active[0], nil
		}
		return "", Diagnostic{"Both wei and incus-provision-dev are installed. Enter the distribution name to connect."}
	}
	if len(names) == 1 {
		return names[0], nil
	}
	return "", Diagnostic{"No standard wei distribution found. Enter the name shown by wsl --list --verbose."}
}

// Windows may emit localized UTF-16 failures on either stream. Extract
// only the structured error code, never arbitrary text or login links.
var serviceCode = regexp.MustCompile(`(?i)Wsl/(?:[a-z0-9_]+/)*0x[0-9a-f]{8}\b`)

func failure(ctx context.Context, code string, err error) Diagnostic {
	if ctx.Err() != nil {
		return Diagnostic{"Timed out waiting for Windows to run the distribution. Check wsl --list --verbose in PowerShell and retry."}
	}
	if strings.HasSuffix(strings.ToLower(code), "0x8007274c") {
		return Diagnostic{"Windows timed out reaching the distribution (" + code + "). Retry when Windows can open a shell in the distribution."}
	}
	if code != "" {
		return Diagnostic{"Windows failed to launch the distribution (" + code + ")."}
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return Diagnostic{fmt.Sprintf("The distribution command exited with code %d. Check the default user and /usr/bin/weid.", exit.ExitCode())}
	}
	return Diagnostic{"Windows could not start the local login command. Check the distribution name and first-run setup."}
}

func connect(ctx context.Context, run command, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		var err error
		name, err = selectName(ctx, run)
		if err != nil {
			return "", err
		}
	}
	if strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\r\n\x00") {
		return "", Diagnostic{"Invalid distribution name."}
	}
	retriedTimeout := false
	for _, delay := range []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second} {
		select {
		case <-ctx.Done():
			return "", Diagnostic{"Local startup timed out. Check the distribution and retry."}
		case <-time.After(delay):
		}
		request := func() (string, string, error) {
			return run(ctx, "--distribution", name, "--cd", "/", "--exec", "/usr/bin/weid", "ui", "--no-open")
		}
		out, stderr, err := request()
		// A service timeout can occur before Linux starts the command. Retry
		// link acquisition once, never a machine operation or token exchange.
		if err != nil && !retriedTimeout && ctx.Err() == nil && strings.HasSuffix(strings.ToLower(serviceCode.FindString(out+"\n"+stderr)), "0x8007274c") {
			retriedTimeout = true
			out, stderr, err = request()
		}
		if err == nil {
			// With public URLs the CLI prints the local-only link on stderr.
			for _, line := range strings.Split(stderr, "\n") {
				if local, ok := strings.CutPrefix(strings.TrimSpace(line), "From this computer: "); ok {
					return local, nil
				}
			}
			for _, line := range strings.Split(out, "\n") {
				if link := strings.TrimSpace(line); strings.HasPrefix(link, "http://") && strings.Contains(link, "/#login=") {
					return link, nil
				}
			}
			return "", Diagnostic{"The daemon did not return a local login link. Check ui.listen in the distribution."}
		}
		switch {
		case strings.Contains(stderr, "permission denied"):
			return "", Diagnostic{"The default Linux user cannot access the daemon socket. Check incus-admin membership."}
		case strings.Contains(stderr, "not running or not listening"):
			continue
		case strings.Contains(stderr, "could not get a login link"):
			return "", Diagnostic{"The daemon refused a login link. Check that ui.listen is enabled."}
		default:
			return "", failure(ctx, serviceCode.FindString(out+"\n"+stderr), err)
		}
	}
	return "", Diagnostic{"The daemon socket is unavailable. Check systemctl status weid in the distribution and retry."}
}
