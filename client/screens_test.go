package client_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func TestScreensOverTheClient(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	spec := testSpec()
	spec.Machines[1].Type = api.MachineVM
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", &api.ProvisioningRequest{Provision: api.ProvisionNever})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	list, err := c.ListScreens(ctx, "shop", "db")
	if err != nil || len(list) != 2 || !list[0].Available {
		t.Fatalf("%+v %v", list, err)
	}
	web, _ := c.ListScreens(ctx, "shop", "web")
	if web[0].Available || !strings.Contains(web[0].Reason, "container") {
		t.Fatalf("%+v", web[0])
	}
	_, err = c.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenConsole})
	if !client.IsScreenUnavailable(err) || !client.IsConflict(err) || client.IsScreenInUse(err) {
		t.Fatalf("%v", err)
	}

	sess, err := c.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole})
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID == "" || sess.Ticket == "" || sess.Kind != api.ScreenConsole {
		t.Fatalf("%+v", sess)
	}
	_, err = c.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole})
	if !client.IsScreenInUse(err) || client.IsScreenUnavailable(err) {
		t.Fatalf("a second console: %v", err)
	}

	ch, err := c.DialScreenChannel(ctx, "shop", "db", sess)
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	if _, err := ch.Write(spice.LinkMess{ChannelType: spice.ChannelMain}.Encode()); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(ch, reply); err != nil || !bytes.Equal(reply, []byte("REDQ")) {
		t.Fatalf("%q %v", reply, err)
	}

	// A refused channel type says why through CloseStatus.
	bad, err := c.DialScreenChannel(ctx, "shop", "db", sess)
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	_, _ = bad.Write(spice.LinkMess{ChannelType: spice.ChannelRecord}.Encode())
	if _, err := io.ReadAll(bad); err != nil {
		t.Fatal(err)
	}
	if code, reason := bad.CloseStatus(); code != 1008 || reason != "channel type not allowed" {
		t.Fatalf("%d %q", code, reason)
	}

	// DELETE ends the session and its open channel says so.
	if err := c.CloseScreen(ctx, "shop", "db", sess.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, ch); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel stayed open after DELETE")
	}
	if code, reason := ch.CloseStatus(); code != 1001 || reason != "session closed" {
		t.Fatalf("%d %q", code, reason)
	}
	if err := c.CloseScreen(ctx, "shop", "db", sess.ID); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	if _, err := c.DialScreenChannel(ctx, "shop", "db", sess); !client.IsNotFound(err) {
		t.Fatalf("a channel of an ended session: %v", err)
	}

	// The desktop.
	d, err := c.OpenScreen(ctx, "shop", "web", api.ScreenRequest{Kind: api.ScreenDesktop, Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	apps, err := c.DesktopApps(ctx, "shop", "web")
	if err != nil || len(apps) == 0 {
		t.Fatalf("%v %v", apps, err)
	}
	if err := c.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: apps[0].ID}); err != nil {
		t.Fatal(err)
	}
	if err := c.LaunchDesktopApp(ctx, "shop", "web", api.DesktopLaunch{}); !client.IsInvalid(err) {
		t.Fatalf("%v", err)
	}
	// Windows, search and switching.
	found, err := c.FindDesktopApps(ctx, "shop", "web", "browser", false, 5)
	if err != nil || len(found.Apps) != 1 || found.Total != 1 || found.Apps[0].ID != "org.mozilla.firefox" {
		t.Fatalf("%+v %v", found, err)
	}
	opened, err := c.OpenDesktopApp(ctx, "shop", "web", api.DesktopLaunch{App: "org.mozilla.firefox"})
	if err != nil || opened.Outcome != "window" || opened.Window == nil || opened.Window.App != "org.mozilla.firefox" {
		t.Fatalf("%+v %v", opened, err)
	}
	ws, err := c.DesktopWindows(ctx, "shop", "web", 0, 0)
	if err != nil || len(ws.Windows) == 0 || ws.Revision == 0 {
		t.Fatalf("%+v %v", ws, err)
	}
	sw, err := c.SwitchDesktopWindow(ctx, "shop", "web", int(opened.Window.ID))
	if err != nil || sw.Focus.ID != opened.Window.ID {
		t.Fatalf("%+v %v", sw, err)
	}
	if _, err := c.SwitchDesktopWindow(ctx, "shop", "web", 99999); !client.IsNotFound(err) {
		t.Fatalf("%v", err)
	}
	closed, err := c.CloseDesktopWindow(ctx, "shop", "web", int(opened.Window.ID), 0)
	if err != nil || closed.Outcome != "closed" {
		t.Fatalf("%+v %v", closed, err)
	}
	if err := c.StopDesktop(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseScreen(ctx, "shop", "web", d.ID); !client.IsNotFound(err) {
		t.Fatalf("stopping the desktop should have ended its session: %v", err)
	}
}

// Shutting the daemon down ends screens (http.Server.Shutdown does not wait
// for hijacked WebSockets) and says why.
func TestScreensEndWhenTheDaemonShutsDown(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	spec := testSpec()
	spec.Machines[1].Type = api.MachineVM
	if _, err := c.PutEnvironment(ctx, "shop", spec); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", &api.ProvisioningRequest{Provision: api.ProvisionNever})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	sess, err := c.OpenScreen(ctx, "shop", "db", api.ScreenRequest{Kind: api.ScreenConsole})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := c.DialScreenChannel(ctx, "shop", "db", sess)
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	_, _ = ch.Write(spice.LinkMess{ChannelType: spice.ChannelMain}.Encode())
	if _, err := io.ReadFull(ch, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go r.d.Shutdown(sctx)
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, ch); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the channel survived the shutdown")
	}
	if code, reason := ch.CloseStatus(); code != 1001 || !strings.Contains(reason, "shutting down") {
		t.Fatalf("%d %q", code, reason)
	}
}
