package daemon

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
)

func logsSocketPath(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "ls")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return filepath.Join(d, "s")
}

// logs.store is auto unless it says otherwise: with the real engine the daemon asks for the store program of
// the package when its socket is there. Without it: 503 and "not installed" with the command that installs it, and
// the machine's status says so. When the package is installed while the daemon runs the next call finds it (no
// restart); when it is removed the calls say "not installed" again.
func TestLogsAutoFollowsThePackageWhileTheDaemonRuns(t *testing.T) {
	o, _ := realOpts(t)
	o.Config.Logs.Socket = logsSocketPath(t)
	if o.Config.Logs.Kind() != "auto" {
		t.Fatalf("the default is %q", o.Config.Logs.Kind())
	}
	d := start(t, o)
	if _, ok := d.logs.(*remote.Auto); !ok {
		t.Fatalf("the store of the daemon is %T", d.logs)
	}
	ctx := context.Background()
	c := client.NewUnix(o.SocketPath)
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}

	// not installed: the status of the machine is readable and says why logs can't be kept; reading answers 503
	st, err := c.MachineLogStatus(ctx, "shop", "web")
	if err != nil || st.Enabled || st.State != api.LogsOff {
		t.Fatalf("logs off, nothing installed: %+v %v", st, err)
	}
	on := true
	st, err = c.SetMachineLogs(ctx, "shop", "web", api.LogSettings{Enabled: &on})
	if err != nil || st.State != api.LogsFailing || !strings.Contains(st.Reason, "not installed") || !strings.Contains(st.Reason, remote.InstallHint) {
		t.Fatalf("on, nothing installed: %+v %v", st, err)
	}
	var ce *client.Error
	_, err = c.QueryLogs(ctx, "shop", "web", client.LogsQuery{})
	if !errors.As(err, &ce) || ce.StatusCode != 503 || ce.Code != api.CodeLogStoreUnavailable || !strings.Contains(ce.Message, remote.InstallHint) {
		t.Fatalf("reading with nothing installed: %v", err)
	}

	// the package is installed: its socket appears, and the very next call uses it
	srv := &remote.Server{Store: memstore.New(logstore.Options{}), Info: "test", Logf: t.Logf, AllowUID: []uint32{uint32(os.Getuid())}}
	ln, err := net.Listen("unix", o.Config.Logs.Socket)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	if _, err := c.QueryLogs(ctx, "shop", "web", client.LogsQuery{}); err != nil {
		t.Fatalf("reading after the package came: %v", err)
	}
	if st, err = c.MachineLogStatus(ctx, "shop", "web"); err != nil || st.State == api.LogsFailing || strings.Contains(st.Reason, "not installed") {
		t.Fatalf("status after the package came: %+v %v", st, err)
	}

	// removed again: "not installed", and nothing else breaks
	_ = srv.Close()
	_, err = c.QueryLogs(ctx, "shop", "web", client.LogsQuery{})
	if !errors.As(err, &ce) || ce.StatusCode != 503 || !strings.Contains(ce.Message, "not installed") {
		t.Fatalf("reading after the package went: %v", err)
	}
	if st, err = c.MachineLogStatus(ctx, "shop", "web"); err != nil || st.State != api.LogsFailing || !strings.Contains(st.Reason, "not installed") {
		t.Fatalf("status after the package went: %+v %v", st, err)
	}
	if _, err := c.Server(ctx); err != nil {
		t.Fatalf("the daemon itself: %v", err)
	}
}

// logs.store: off keeps no logs, and the logs API says so (501), naming the setting.
func TestLogsOffAnswers501(t *testing.T) {
	o, _ := realOpts(t)
	o.Config.Logs.Store = "off"
	d := start(t, o)
	if d.logs != nil {
		t.Fatalf("a store was made: %T", d.logs)
	}
	ctx := context.Background()
	c := client.NewUnix(o.SocketPath)
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/p", Owner: api.Owner{UID: 1000, GID: 1000},
		Machines: []api.MachineSpec{api.NewMachineSpec("web", "images:debian/13/cloud")}}
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	var ce *client.Error
	_, err := c.MachineLogStatus(ctx, "shop", "web")
	if !errors.As(err, &ce) || ce.StatusCode != 501 {
		t.Fatalf("%v", err)
	}
}

// "remote" always asks for the program; "auto" and "remote" differ only in that auto is the default.
func TestLogsRemoteIsAlwaysAsked(t *testing.T) {
	o, _ := realOpts(t)
	o.Config.Logs.Store = "remote"
	o.Config.Logs.Socket = logsSocketPath(t)
	d := start(t, o)
	if _, ok := d.logs.(*remote.Client); !ok {
		t.Fatalf("%T", d.logs)
	}
}

// The fake engine has no package to look for: with the default it makes a store of its own.
func TestFakeEngineKeepsItsOwnStoreWithAuto(t *testing.T) {
	o := opts(t)
	d := start(t, o)
	if d.logs != nil {
		t.Fatalf("the fake daemon opened %T", d.logs)
	}
}
