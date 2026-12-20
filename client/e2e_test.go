package client_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/daemon"
	_ "github.com/moriyoshi/wei/internal/daemon/fakeengine" // the in-memory engine
)

type rig struct {
	t      *testing.T
	d      *daemon.Daemon
	socket string
	c      *client.Client
	opts   daemon.Options
}

func startDaemon(t *testing.T, mut ...func(*daemon.Options)) *rig {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.UI.Listen = "127.0.0.1:0"
	o := daemon.Options{
		SocketPath: filepath.Join(dir, "api.socket"), StateDir: filepath.Join(dir, "state"), Config: cfg,
		FakeEngine: true, UIFiles: fstest.MapFS{"index.html": {Data: []byte("<title>ui</title>")}},
	}
	for _, m := range mut {
		m(&o)
	}
	d, err := daemon.Start(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d.Shutdown(ctx)
	})
	return &rig{t: t, d: d, socket: o.SocketPath, c: client.NewUnix(o.SocketPath), opts: o}
}

func testSpec() api.EnvironmentSpec {
	web := api.NewMachineSpec("web", "images:debian/13/cloud")
	fp := api.NewForwardedPort(80, 8080)
	pn := api.NewPrivateNetwork("192.168.56.10")
	web.Networks = []api.NetworkSpec{{Forwarded: &fp}, {Private: &pn}}
	web.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/shop", Guest: "/vagrant"}}
	boot := api.NewShellProvisioner("bootstrap", "apt-get update\necho \"$GREETING\"")
	boot.Env = map[string]string{"GREETING": "hello", "TOKEN": "hunter2"}
	boot.SensitiveEnv = []string{"TOKEN"}
	web.Provisioners = []api.ProvisionerSpec{{Shell: &boot}}
	db := api.NewMachineSpec("db", "images:debian/13/cloud")
	return api.EnvironmentSpec{ProjectPath: "/home/u/shop", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{web, db}}
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestEndToEndOverUnixSocket(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c

	srv, err := c.Server(ctx)
	if err != nil || srv.APIVersion != "1.0" || !srv.Host.IncusReady {
		t.Fatalf("%+v %v", srv, err)
	}
	envs, err := c.ListEnvironments(ctx)
	if err != nil || envs == nil || len(envs) != 0 {
		t.Fatalf("empty list: %#v %v", envs, err)
	}

	// Before any command: PUT the resolved spec. It is safe to repeat.
	for range 2 {
		env, err := c.PutEnvironment(ctx, "shop", testSpec())
		if err != nil || len(env.Machines) != 2 || env.Machines[0].State != api.StateNotCreated {
			t.Fatalf("%+v %v", env, err)
		}
	}
	spec, err := c.GetEnvironmentSpec(ctx, "shop")
	if err != nil || spec.Machines[0].Provisioners[0].Shell.Env["TOKEN"] != "***" || spec.Machines[0].Provisioners[0].Shell.Env["GREETING"] != "hello" {
		t.Fatalf("redaction: %+v %v", spec.Machines[0].Provisioners[0].Shell, err)
	}

	// vagrant up, streaming.
	op, err := c.Up(ctx, "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []api.EventKind
	var out strings.Builder
	var lastMsg string
	final, err := op.Follow(ctx, func(ev api.OperationEvent) error {
		kinds = append(kinds, ev.Kind)
		if ev.Kind == api.EventOutput {
			out.Write(ev.Data)
		}
		if ev.Kind == api.EventStep {
			lastMsg = ev.Message
		}
		return nil
	})
	if err != nil || final.Status != api.OpSucceeded || final.ID != op.ID {
		t.Fatalf("%+v %v", final, err)
	}
	if kinds[len(kinds)-1] != api.EventDone || !strings.Contains(out.String(), "+ apt-get update") || lastMsg == "" {
		t.Fatalf("kinds %v output %q", kinds, out.String())
	}
	if strings.Contains(out.String(), "hunter2") {
		t.Fatal("a sensitive value reached the output")
	}

	// status, port, ssh-config.
	env, err := c.GetEnvironment(ctx, "shop")
	if err != nil || env.Machines[0].State != api.StateRunning || env.Machines[1].State != api.StateRunning {
		t.Fatalf("%+v %v", env, err)
	}
	m, err := c.GetMachine(ctx, "shop", "web")
	if err != nil || len(m.Ports) != 1 || m.Ports[0].Host != 8080 || len(m.Addresses) != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	cfg, err := c.SSHConfig(ctx, "shop", "web")
	if err != nil || cfg.User != "vagrant" || cfg.Port == 0 || len(cfg.HostKeys) == 0 {
		t.Fatalf("%+v %v", cfg, err)
	}
	if k, err := c.SSHKey(ctx, "shop", "web"); err != nil || k.PrivateKey == "" {
		t.Fatalf("ssh key: %v", err)
	}

	// A second up changes nothing: no `once` provisioner reruns.
	op, _ = c.Up(ctx, "shop", nil)
	out.Reset()
	if _, err := op.Follow(ctx, func(ev api.OperationEvent) error {
		if ev.Kind == api.EventOutput {
			out.Write(ev.Data)
		}
		return nil
	}); err != nil || out.Len() != 0 {
		t.Fatalf("second up produced output %q (%v)", out.String(), err)
	}
	// provision with --provision-with reruns a named provisioner.
	req := api.NewProvisionRequest()
	req.Machines, req.Only = []api.Name{"web"}, []string{"bootstrap"}
	op, err = c.Provision(ctx, "shop", &req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	// Snapshots.
	for _, name := range []string{"s1", "s2"} {
		op, err := c.SaveSnapshot(ctx, "shop", "web", name, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := op.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.SaveSnapshot(ctx, "shop", "web", "s1", false); !client.IsConflict(err) {
		t.Fatalf("duplicate snapshot: %v", err)
	}
	snaps, err := c.ListSnapshots(ctx, "shop", "web")
	if err != nil || len(snaps) != 2 {
		t.Fatalf("%+v %v", snaps, err)
	}
	op, _ = c.RestoreSnapshot(ctx, "shop", "web", "s1", nil)
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	op, _ = c.DeleteSnapshot(ctx, "shop", "web", "s2")
	op.Wait(ctx)
	if snaps, _ = c.ListSnapshots(ctx, "shop", "web"); len(snaps) != 1 {
		t.Fatalf("%+v", snaps)
	}

	// Snapshots of the whole environment.
	op, err = c.SaveEnvironmentSnapshot(ctx, "shop", "all", nil)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := op.Wait(ctx); err != nil || len(done.Machines) != 2 {
		t.Fatalf("%+v %v", done, err)
	}
	if _, err := c.SaveEnvironmentSnapshot(ctx, "shop", "all", nil); !client.IsConflict(err) {
		t.Fatalf("duplicate environment snapshot: %v", err)
	}
	envSnaps, err := c.ListEnvironmentSnapshots(ctx, "shop")
	// s1 was saved on web alone, so it is listed but incomplete.
	if err != nil || len(envSnaps) != 2 || envSnaps[0].Complete || envSnaps[1].Name != "all" || !envSnaps[1].Complete {
		t.Fatalf("%+v %v", envSnaps, err)
	}
	op, _ = c.RestoreEnvironmentSnapshot(ctx, "shop", "all", nil)
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	op, _ = c.DeleteEnvironmentSnapshot(ctx, "shop", "all")
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteEnvironmentSnapshot(ctx, "shop", "all"); !client.IsNotFound(err) {
		t.Fatalf("delete of a snapshot nobody has: %v", err)
	}

	// suspend / resume / halt / reload.
	for _, step := range []struct {
		name string
		do   func() (*client.Operation, error)
		want api.MachineState
	}{
		{"suspend", func() (*client.Operation, error) { return c.Suspend(ctx, "shop", "web") }, api.StateSaved},
		{"resume", func() (*client.Operation, error) { return c.Resume(ctx, "shop", "web") }, api.StateRunning},
		{"halt", func() (*client.Operation, error) {
			r := api.NewStoppingRequest()
			r.Machines = []api.Name{"web"}
			return c.Halt(ctx, "shop", &r)
		}, api.StatePoweroff},
		{"reload", func() (*client.Operation, error) {
			r := api.NewProvisioningRequest()
			r.Machines, r.Provision = []api.Name{"web"}, api.ProvisionNever
			return c.Reload(ctx, "shop", &r)
		}, api.StateRunning},
	} {
		op, err := step.do()
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if _, err := op.Wait(ctx); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if m, _ := c.GetMachine(ctx, "shop", "web"); m.State != step.want {
			t.Fatalf("after %s: %s, want %s", step.name, m.State, step.want)
		}
	}

	// History.
	ops, err := c.ListOperations(ctx, "shop", 3)
	if err != nil || len(ops) != 3 || ops[0].CreatedAt.Before(ops[2].CreatedAt) {
		t.Fatalf("%+v %v", ops, err)
	}
	// One machine's operations are asked for with the filter, which applies before the limit.
	if mine, err := c.ListMachineOperations(ctx, "shop", "web", 2); err != nil || len(mine) != 2 {
		t.Fatalf("operations of web: %+v %v", mine, err)
	}
	if mine, err := c.ListMachineOperations(ctx, "shop", "nobody", 2); err != nil || len(mine) != 0 {
		t.Fatalf("operations of a machine that is not there: %+v %v", mine, err)
	}
	if _, err := c.ListMachineOperations(ctx, "", "web", 2); err == nil || !strings.Contains(err.Error(), "environment") {
		t.Fatalf("a machine without its environment: %v", err)
	}
	if got, err := c.GetOperation(ctx, ops[0].ID); err != nil || got.ID != ops[0].ID {
		t.Fatalf("%+v %v", got, err)
	}
	// The log of a finished operation replays.
	var n int
	if _, err := c.FollowOperation(ctx, ops[2].ID, func(api.OperationEvent) error { n++; return nil }); err != nil || n < 2 {
		t.Fatalf("replay: %d events, %v", n, err)
	}

	// destroy leaves nothing behind, then the environment can be forgotten.
	op, _ = c.Destroy(ctx, "shop", nil)
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	env, _ = c.GetEnvironment(ctx, "shop")
	for _, m := range env.Machines {
		if m.State != api.StateNotCreated {
			t.Fatalf("%+v", m)
		}
	}
	if err := c.DeleteEnvironment(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetEnvironment(ctx, "shop"); !client.IsNotFound(err) {
		t.Fatalf("got %v", err)
	}
}

func TestTypedErrors(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c

	bad := testSpec()
	bad.Machines[0].CPUs = -1
	bad.Machines[1].Name = "web"
	_, err := c.PutEnvironment(ctx, "shop", bad)
	var e *client.Error
	if !client.IsInvalid(err) || !errors.As(err, &e) || len(e.Fields) < 2 {
		t.Fatalf("got %v", err)
	}
	got := map[string]bool{}
	for _, f := range e.Fields {
		got[f.Pointer] = true
	}
	if !got["/machines/0/cpus"] || !got["/machines/1/name"] {
		t.Fatalf("%+v", e.Fields)
	}
	if !strings.Contains(err.Error(), "/machines/0/cpus") {
		t.Fatalf("Error() should list the fields: %v", err)
	}

	if _, err := c.GetEnvironment(ctx, "nope"); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.GetOperation(ctx, "00000000-0000-0000-0000-000000000000"); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.Up(ctx, "nope", nil); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.GetEnvironment(ctx, "bad/name"); !client.IsInvalid(err) && !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.CreateSession(ctx, "x"); !client.IsForbidden(err) {
		t.Fatalf("sessions on the socket: %v", err)
	}
	if client.IsNotFound(nil) || client.IsConflict(errors.New("x")) {
		t.Fatal("false positives")
	}
	if _, ok := client.BusyOperation(errors.New("x")); ok {
		t.Fatal("BusyOperation on a plain error")
	}

	// Something that isn't our server.
	ts := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	})
	_, err = client.NewHTTP(ts).Server(ctx)
	if !errors.As(err, &e) || e.StatusCode != 502 || !strings.Contains(e.Message, "bad gateway") {
		t.Fatalf("%v", err)
	}
	ts = httptestServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "not json") })
	if _, err = client.NewHTTP(ts).Server(ctx); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestBusyMachineAndCancel(t *testing.T) {
	r := startDaemon(t, func(o *daemon.Options) { o.FakeStepDelay = 5 * time.Second })
	ctx, c := ctxT(t), r.c
	if _, err := c.PutEnvironment(ctx, "shop", testSpec()); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	sr := api.NewStoppingRequest()
	sr.Machines = []api.Name{"web"}
	_, err = c.Halt(ctx, "shop", &sr)
	holder, ok := client.BusyOperation(err)
	if !client.IsConflict(err) || !ok || holder != op.ID {
		t.Fatalf("got %v (holder %q, want %q)", err, holder, op.ID)
	}
	m, _ := c.GetMachine(ctx, "shop", "web")
	if m.Operation != op.ID {
		t.Fatalf("machine doesn't show its operation: %+v", m)
	}

	if err := op.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	final, err := op.Wait(ctx)
	var fe *client.FailedError
	if !errors.As(err, &fe) || final.Status != api.OpCancelled {
		t.Fatalf("%+v %v", final, err)
	}
	if err := c.CancelOperation(ctx, op.ID); !client.IsConflict(err) {
		t.Fatalf("cancelling a finished operation: %v", err)
	}
}

func TestFailedOperationIsReported(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	spec := testSpec()
	spec.Machines[0].Provisioners[0].Shell.Script = "echo before\nexit 7\n"
	c.PutEnvironment(ctx, "shop", spec)
	req := api.NewProvisioningRequest()
	req.Machines = []api.Name{"web"}
	op, _ := c.Up(ctx, "shop", &req)
	final, err := op.Wait(ctx)
	var fe *client.FailedError
	if !errors.As(err, &fe) || final.Status != api.OpFailed || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("%+v %v", final, err)
	}
	m, _ := c.GetMachine(ctx, "shop", "web")
	if p := m.Provisioners[0]; p.Status != api.ProvFailed || p.ExitCode == nil || *p.ExitCode != 7 {
		t.Fatalf("%+v", p)
	}
}

func tarOf(files map[string]string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for name, content := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))})
		tw.Write([]byte(content))
	}
	tw.Close()
	return b.Bytes()
}

func TestUploadsAndFileProvisioners(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	archive := tarOf(map[string]string{"a.conf": "x=1\n"})
	up, err := c.Upload(ctx, bytes.NewReader(archive), "application/x-tar")
	if err != nil || up.Size != int64(len(archive)) || len(up.ID) != 64 {
		t.Fatalf("%+v %v", up, err)
	}
	again, err := c.Upload(ctx, bytes.NewReader(archive), "application/x-tar")
	if err != nil || again.ID != up.ID {
		t.Fatalf("identical content should give the same id: %+v %v", again, err)
	}
	if _, err := c.Upload(ctx, strings.NewReader("x"), "text/plain"); err == nil {
		t.Fatal("wrong content type accepted")
	}

	spec := testSpec()
	spec.Machines[0].Provisioners = append(spec.Machines[0].Provisioners, api.ProvisionerSpec{File: &api.FileProvisioner{
		Name: "conf", Run: api.RunOnce, Upload: up.ID, Destination: "/etc/app",
	}})
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	// A reference to something that was never uploaded is a 400 naming it.
	spec.Machines[0].Provisioners[1].File.Upload = api.UploadID(strings.Repeat("0", 64))
	_, err = c.PutEnvironment(ctx, "shop2", spec)
	var e *client.Error
	if !errors.As(err, &e) || len(e.Fields) != 1 || e.Fields[0].Pointer != "/machines/0/provisioners/1/upload" {
		t.Fatalf("%v", err)
	}

	req := api.NewProvisioningRequest()
	req.Machines = []api.Name{"web"}
	op, _ := c.Up(ctx, "shop", &req)
	var text strings.Builder
	op.Follow(ctx, func(ev api.OperationEvent) error { text.Write(ev.Data); return nil })
	if !strings.Contains(text.String(), "unpacked upload") {
		t.Fatalf("%q", text.String())
	}
	op, err = c.UploadToMachine(ctx, "shop", "web", api.UploadRequest{Upload: up.ID, Destination: "/tmp/stuff"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	// A big, streamed body.
	big := bytes.Repeat([]byte("0123456789"), 1<<20) // 10 MB
	res, err := c.Upload(ctx, bytes.NewReader(big), "application/octet-stream")
	if err != nil || res.Size != int64(len(big)) {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestBoxes(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	op, err := c.AddBox(ctx, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	var pct []int
	if _, err := op.Follow(ctx, func(ev api.OperationEvent) error {
		if ev.Kind == api.EventProgress && ev.Percent != nil {
			pct = append(pct, *ev.Percent)
		}
		return nil
	}); err != nil || len(pct) == 0 || pct[len(pct)-1] != 100 {
		t.Fatalf("%v %v", pct, err)
	}
	boxes, err := c.ListBoxes(ctx)
	if err != nil || len(boxes) != 1 || boxes[0].Name != "team/web" || boxes[0].Type != api.MachineVM {
		t.Fatalf("%+v %v", boxes, err)
	}
	if _, err := c.AddBox(ctx, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "1.0"}); !client.IsConflict(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.AddBox(ctx, api.BoxAdd{Name: "x", URL: "http://insecure/x"}); !client.IsInvalid(err) {
		t.Fatalf("%v", err)
	}
	op, err = c.RemoveBox(ctx, boxes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	op.Wait(ctx)
	if boxes, _ = c.ListBoxes(ctx); len(boxes) != 0 {
		t.Fatalf("%+v", boxes)
	}
}

func TestTerminalOverSocket(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	c.PutEnvironment(ctx, "shop", testSpec())
	if _, err := c.OpenTerminal(ctx, "shop", "web", client.TerminalOptions{}); !client.IsConflict(err) {
		t.Fatalf("terminal to a machine that isn't running: %v", err)
	}
	req := api.NewProvisioningRequest()
	req.Machines, req.Provision = []api.Name{"web"}, api.ProvisionNever
	op, _ := c.Up(ctx, "shop", &req)
	op.Wait(ctx)

	term, err := c.OpenTerminal(ctx, "shop", "web", client.TerminalOptions{Cols: 132, Rows: 43})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	readUntil := func(want string) {
		t.Helper()
		var got strings.Builder
		buf := make([]byte, 256)
		for !strings.Contains(got.String(), want) {
			n, err := term.Read(buf)
			if err != nil {
				t.Fatalf("read: %v (have %q, want %q)", err, got.String(), want)
			}
			got.Write(buf[:n])
		}
	}
	readUntil("(132x43)")
	fmt.Fprint(term, "ls\r")
	readUntil("ls\r\n$ ")
	if err := term.Resize(90, 30); err != nil {
		t.Fatal(err)
	}
	readUntil("[resized to 90x30]")
	fmt.Fprint(term, "exit\r")
	if _, err := io.Copy(io.Discard, term); err != nil {
		t.Fatal(err)
	}
	if code, ok := term.ExitCode(); !ok || code != 0 {
		t.Fatalf("exit %d %v", code, ok)
	}
}

func TestWatchStateAndReplayAfterReconnect(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	c.PutEnvironment(ctx, "shop", testSpec())
	w := c.WatchState(ctx)
	defer w.Close()
	first, err := w.Next()
	if err != nil || first.Kind != api.StateKindSnapshot || len(first.Environments) != 1 {
		t.Fatalf("%+v %v", first, err)
	}
	req := api.NewProvisioningRequest()
	req.Machines, req.Provision = []api.Name{"db"}, api.ProvisionNever
	op, _ := c.Up(ctx, "shop", &req)
	var sawRunning bool
	for !sawRunning {
		ev, err := w.Next()
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == api.StateKindEnvironment && ev.Environment.Machines[1].State == api.StateRunning {
			sawRunning = true
		}
	}
	op.Wait(ctx)
}

func httptestServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String()
}

func TestLaunchBoxThroughTheClient(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	add, err := c.AddBox(ctx, api.BoxAdd{Name: "team/web", Type: api.MachineVM, Version: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	add.Wait(ctx)
	boxes, _ := c.ListBoxes(ctx)
	if len(boxes) != 1 {
		t.Fatalf("%+v", boxes)
	}

	w := c.WatchState(ctx)
	defer w.Close()
	if first, err := w.Next(); err != nil || first.Kind != api.StateKindSnapshot {
		t.Fatalf("%+v %v", first, err)
	}

	fp := api.NewForwardedPort(80, 18080)
	op, err := c.LaunchBox(ctx, boxes[0].ID, api.BoxLaunch{Name: "scratch", ForwardedPorts: []api.ForwardedPort{fp}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.LaunchBox(ctx, boxes[0].ID, api.BoxLaunch{Name: "scratch"}); !client.IsConflict(err) {
		t.Fatalf("a second launch of one name: %v", err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	env, err := c.GetEnvironment(ctx, "scratch")
	if err != nil || env.LaunchedFrom != "team/web" || env.ProjectPath != "" || env.Machines[0].Ports[0].Host != 18080 {
		t.Fatalf("%+v %v", env, err)
	}
	if _, err := c.LaunchBox(ctx, "abcdef012345", api.BoxLaunch{Name: "other"}); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.LaunchBox(ctx, boxes[0].ID, api.BoxLaunch{Name: "bad", CPUs: -1}); !client.IsInvalid(err) {
		t.Fatalf("%v", err)
	}

	d, err := c.Destroy(ctx, "scratch", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetEnvironment(ctx, "scratch"); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	// The web UI is told; the log is still there to read.
	for {
		ev, err := w.Next()
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == api.StateKindEnvironmentRemoved && ev.Name == "scratch" {
			break
		}
	}
	n := 0
	if _, err := c.FollowOperation(ctx, d.ID, func(api.OperationEvent) error { n++; return nil }); err != nil || n < 2 {
		t.Fatalf("%d events, %v", n, err)
	}
}
