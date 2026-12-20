package obihost

import (
	"fmt"
	"os"
	"strconv"
)

// Capabilities are the six OBI runs with, and nothing else (spike, Q4: bpf, perfmon, sys_ptrace, dac_read_search and net_raw are what it needs,
// checkpoint_restore is what OTEL_EBPF_ENFORCE_SYS_CAPS requires of it).
var Capabilities = []string{"bpf", "perfmon", "sys_ptrace", "dac_read_search", "net_raw", "checkpoint_restore"}

// Tools are the util-linux programs the helper starts OBI through. They are found by absolute path, never through PATH.
type Tools struct{ Nsenter, Unshare, Setpriv string }

// FindTools looks for the three in the places a Debian or Ubuntu system has them.
func FindTools() (Tools, error) {
	find := func(name string) (string, error) {
		for _, d := range []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
			p := d + "/" + name
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
				return p, nil
			}
		}
		return "", fmt.Errorf("%s (the package util-linux) is not installed", name)
	}
	var t Tools
	var err error
	if t.Nsenter, err = find("nsenter"); err != nil {
		return t, err
	}
	if t.Unshare, err = find("unshare"); err != nil {
		return t, err
	}
	t.Setpriv, err = find("setpriv")
	return t, err
}

// Launch is what is needed to start one OBI.
type Launch struct {
	Tools
	// Program is the OBI file; Config is the file made by obi.ConfigYAML.
	Program, Config string
	// UID and GID are the unprivileged user OBI runs as.
	UID, GID int
}

func capList(prefix string) string {
	s := prefix + "-all"
	for _, c := range Capabilities {
		s += ",+" + c
	}
	return s
}

// Argv is the command that starts OBI inside the PID namespace of the process pid (the init process of the container), as the unprivileged user with
// the six capabilities:
//
//	nsenter --target PID --pid -- unshare --mount --mount-proc setpriv --reuid UID --regid GID --clear-groups --bounding-set ... --inh-caps ... --ambient-caps ...
//	        --pdeathsig KILL --no-new-privs OBI -config FILE
//
// nsenter forks into the namespace; unshare gives that child its own mount namespace with a /proc of the container's PID namespace, so that OBI sees the
// processes of the container and no others; setpriv drops to the user and keeps the six capabilities; pdeathsig makes OBI die when its launcher does.
func (l Launch) Argv(pid int64) []string {
	return []string{
		l.Nsenter, "--target", strconv.FormatInt(pid, 10), "--pid", "--",
		l.Unshare, "--mount", "--mount-proc",
		l.Setpriv,
		"--reuid", strconv.Itoa(l.UID), "--regid", strconv.Itoa(l.GID), "--clear-groups",
		"--bounding-set", capList(""), "--inh-caps", capList(""), "--ambient-caps", capList(""),
		"--pdeathsig", "KILL", "--no-new-privs",
		l.Program, "-config", l.Config,
	}
}
