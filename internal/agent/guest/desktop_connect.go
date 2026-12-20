//go:build !windows

package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/desktop"
)

// Exit codes of `desktop connect`, which the supervisor reads from the exec.
const (
	ConnectNoDesktop = 3 // nothing to connect to
	ConnectTooOld    = 4 // the running agent has no desktop API
)

// DesktopConnect is `wei-agent desktop connect`: it joins its
// stdin and stdout to the desktop's SPICE socket. The supervisor runs it
// through exec, once per SPICE channel. As root it asks the agent which user
// owns the desktop and becomes that user before it touches the socket, so
// the SPICE socket needs to be reachable by that user only. runtimeDir may be
// given when it runs as the user already.
func DesktopConnect(stdin io.Reader, stdout, stderr io.Writer, runtimeDir string) int {
	rd := runtimeDir
	if os.Geteuid() == 0 {
		st, code, err := agentDesktopStatus()
		if err != nil {
			fmt.Fprintln(stderr, "desktop connect:", err)
			return code
		}
		if !st.Running {
			fmt.Fprintln(stderr, "desktop connect: no desktop is running")
			return ConnectNoDesktop
		}
		if err := dropTo(st.User); err != nil {
			fmt.Fprintln(stderr, "desktop connect:", err)
			return 1
		}
		rd = st.RuntimeDir
	}
	if rd == "" {
		rd = os.Getenv("XDG_RUNTIME_DIR")
	}
	if rd == "" {
		fmt.Fprintln(stderr, "desktop connect: no runtime directory")
		return 1
	}
	conn, err := net.DialTimeout("unix", filepath.Join(rd, desktop.SpiceSocket), 3*time.Second)
	if err != nil {
		fmt.Fprintln(stderr, "desktop connect:", err)
		return ConnectNoDesktop
	}
	defer conn.Close()
	var wg sync.WaitGroup
	wg.Add(2)
	done := make(chan struct{}, 2)
	go func() { defer wg.Done(); _, _ = io.Copy(conn, stdin); done <- struct{}{} }()
	go func() { defer wg.Done(); _, _ = io.Copy(stdout, conn); done <- struct{}{} }()
	<-done // either side ending ends the viewer's channel
	conn.Close()
	return 0
}

// dropTo makes this process the named user, for good.
func dropTo(name string) error {
	u, err := user.Lookup(name)
	if err != nil {
		return fmt.Errorf("no user %q", name)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil || uid == 0 {
		return fmt.Errorf("refusing to become user %q", name)
	}
	var groups []int
	if ids, err := u.GroupIds(); err == nil {
		for _, s := range ids {
			if g, err := strconv.Atoi(s); err == nil {
				groups = append(groups, g)
			}
		}
	}
	if len(groups) == 0 {
		groups = []int{gid}
	}
	if err := syscall.Setgroups(groups); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	if err := syscall.Setuid(uid); err != nil {
		return err
	}
	if os.Geteuid() == 0 || os.Getuid() == 0 {
		return errors.New("could not drop privileges")
	}
	return nil
}

// agentDesktopStatus asks the running agent (starting it if needed through the
// same path as `connect`) for the desktop's state. The code is the exit
// status to use on error.
func agentDesktopStatus() (*api.DesktopStatus, int, error) {
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", api.SocketPath)
	}}, Timeout: 10 * time.Second}
	resp, err := hc.Get("http://agent" + api.PathDesktop)
	if err != nil {
		return nil, 1, fmt.Errorf("the agent does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ConnectTooOld, errors.New("the guest agent is too old: it has no desktop")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 1, fmt.Errorf("the agent answered %s", resp.Status)
	}
	var st api.DesktopStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st); err != nil {
		return nil, 1, err
	}
	return &st, 0, nil
}
