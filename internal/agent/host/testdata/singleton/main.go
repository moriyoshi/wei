// Command singleton is a program that runs once per session bus, as a
// GApplication does: the first copy owns a well-known name on the bus of its
// session and opens a window; a later copy on the same bus finds the name
// taken, hands over (here: just says so) and ends at once without a window.
// It is for TestPodmanConsoleBesideOurDesktop, which starts it on a console
// session and on our own desktop for the same user, on two different buses.
//
// The window is a terminal that shows which display it is on: foot's on a
// Wayland desktop, xterm's on an X display.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/internal/agent/console"
)

func main() {
	addr := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	path, ok := cutPrefix(addr, "unix:path=")
	if !ok {
		fmt.Fprintln(os.Stderr, "singleton: no session bus address:", addr)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := console.Dial(ctx, path, os.Getuid(), true)
	if err != nil {
		fmt.Fprintln(os.Stderr, "singleton:", err)
		os.Exit(2)
	}
	defer c.Close()
	// DBUS_NAME_FLAG_DO_NOT_QUEUE = 4; the reply 1 is "primary owner".
	r, err := c.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "RequestName", "su", "test.wei.Single", uint32(4))
	if err != nil || len(r) != 1 {
		fmt.Fprintln(os.Stderr, "singleton: RequestName:", err)
		os.Exit(2)
	}
	if got, _ := r[0].(uint32); got != 1 {
		fmt.Println("singleton: already running on this bus (" + strconv.Itoa(int(got)) + "), handing over")
		return
	}
	var cmd *exec.Cmd
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "" && os.Getenv("DISPLAY") == "":
		cmd = exec.Command("foot", "-T", "singleton-wayland", "sleep", "600")
	default:
		cmd = exec.Command("xterm", "-T", "singleton-x11", "-e", "sleep", "600")
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "singleton:", err)
		os.Exit(1)
	}
}

func cutPrefix(s, p string) (string, bool) {
	if len(s) >= len(p) && s[:len(p)] == p {
		// a list of addresses or options after the path is not understood
		rest := s[len(p):]
		for i := 0; i < len(rest); i++ {
			if rest[i] == ',' {
				return rest[:i], true
			}
		}
		return rest, true
	}
	return "", false
}
