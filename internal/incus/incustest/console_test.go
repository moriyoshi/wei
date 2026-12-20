package incustest_test

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func newVM(t *testing.T, f *incustest.Fake, name, typ string, start bool) {
	t.Helper()
	ctx := context.Background()
	// A VM's first start restarts it, which ends a console: keep that out of
	// these tests (it is tried on its own in TestVGAConsoleEndsWithItsInstance).
	f.SetFirstBootRestart(-1, 0)
	f.AddRemoteImage("https://images.example", "debian", typ)
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: typ}
	if err := f.CreateInstance(ctx, api.InstancesPost{Name: name, Type: api.InstanceType(typ)}, img, nil); err != nil {
		t.Fatal(err)
	}
	if start {
		if err := f.SetState(ctx, name, api.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
			t.Fatal(err)
		}
	}
}

// linkChannel speaks to one channel of a console and returns the viewer's end
// and the Channel call's result.
func linkChannel(t *testing.T, c incus.Console, typ uint8) (net.Conn, <-chan error) {
	t.Helper()
	a, b := net.Pipe()
	errc := make(chan error, 1)
	go func() { errc <- c.Channel(context.Background(), b) }()
	_ = a.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := a.Write(spice.LinkMess{ChannelType: typ}.Encode()); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	if _, err := a.Read(reply); err != nil || !bytes.Equal(reply, []byte("REDQ")) {
		t.Fatalf("link reply %q: %v", reply, err)
	}
	return a, errc
}

func wait(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestVGAConsoleRefusesWhatIncusRefuses(t *testing.T) {
	f := incustest.New()
	ctx := context.Background()
	newVM(t, f, "vm", "virtual-machine", false)
	newVM(t, f, "ct", "container", true)

	if _, err := f.OpenVGAConsole(ctx, "nope", false); !incus.IsNotFound(err) {
		t.Errorf("missing: %v", err)
	}
	if _, err := f.OpenVGAConsole(ctx, "ct", false); err == nil || !strings.Contains(err.Error(), "only supported by virtual machines") {
		t.Errorf("container: %v", err)
	}
	if _, err := f.OpenVGAConsole(ctx, "vm", false); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("stopped: %v", err)
	}
	if f.ConsolesOpened() != 0 {
		t.Errorf("%d consoles opened", f.ConsolesOpened())
	}
}

func TestVGAConsoleIsOneSessionWithManyChannels(t *testing.T) {
	f := incustest.New()
	ctx := context.Background()
	newVM(t, f, "vm", "virtual-machine", true)

	c, err := f.OpenVGAConsole(ctx, "vm", false)
	if err != nil {
		t.Fatal(err)
	}
	// Incus's message for a second session is a plain error with no code.
	_, err = f.OpenVGAConsole(ctx, "vm", false)
	if err == nil || !incus.IsConsoleInUse(err) {
		t.Fatalf("a second session: %v", err)
	}

	var conns []net.Conn
	var ends []<-chan error
	for _, typ := range []uint8{spice.ChannelMain, spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor} {
		a, e := linkChannel(t, c, typ)
		conns, ends = append(conns, a), append(ends, e)
	}
	if f.OpenConsoles() != 1 || f.ConsoleChannels() != 4 {
		t.Fatalf("consoles %d, channels %d", f.OpenConsoles(), f.ConsoleChannels())
	}

	// Force takes it over: the old session ends, with all its channels.
	c2, err := f.OpenVGAConsole(ctx, "vm", true)
	if err != nil {
		t.Fatalf("force: %v", err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the old session was not ended")
	}
	for i, e := range ends {
		select {
		case <-e:
		case <-time.After(5 * time.Second):
			t.Fatalf("channel %d of the old session is still open", i)
		}
		conns[i].Close()
	}
	// Closing the old one must not end the new one.
	c.Close()
	if f.OpenConsoles() != 1 {
		t.Fatalf("%d consoles", f.OpenConsoles())
	}
	// A channel on an ended console is refused.
	a, b := net.Pipe()
	defer a.Close()
	if err := c.Channel(ctx, b); err == nil {
		t.Error("a channel was opened on an ended console")
	}
	c2.Close()
	wait(t, "everything to close", func() bool { return f.OpenConsoles() == 0 && f.ConsoleChannels() == 0 })
}

func TestVGAConsoleEndsWithItsInstance(t *testing.T) {
	for _, how := range []string{"stop", "reboot"} {
		t.Run(how, func(t *testing.T) {
			f := incustest.New()
			ctx := context.Background()
			newVM(t, f, "vm", "virtual-machine", true)
			c, err := f.OpenVGAConsole(ctx, "vm", false)
			if err != nil {
				t.Fatal(err)
			}
			a, e := linkChannel(t, c, spice.ChannelMain)
			defer a.Close()
			if how == "stop" {
				err = f.SetState(ctx, "vm", api.InstanceStatePut{Action: "stop", Timeout: -1, Force: true})
			} else {
				f.Reboot("vm", 20*time.Millisecond)
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-c.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the console outlived the instance's run")
			}
			select {
			case <-e:
			case <-time.After(5 * time.Second):
				t.Fatal("the channel outlived the instance's run")
			}
			wait(t, "no console left", func() bool { return f.OpenConsoles() == 0 && f.ConsoleChannels() == 0 })
		})
	}
}

// A VM's first start restarts it, as a cloud image does: Incus's console of
// the first run ends with it, and a viewer has to open another.
func TestVGAConsoleDoesNotSurviveTheFirstBootRestart(t *testing.T) {
	f := incustest.New()
	ctx := context.Background()
	f.AddRemoteImage("https://images.example", "debian", "virtual-machine")
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: "virtual-machine"}
	if err := f.CreateInstance(ctx, api.InstancesPost{Name: "vm", Type: api.InstanceTypeVM}, img, nil); err != nil {
		t.Fatal(err)
	}
	f.SetFirstBootRestart(100*time.Millisecond, 50*time.Millisecond)
	if err := f.SetState(ctx, "vm", api.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
		t.Fatal(err)
	}
	c, err := f.OpenVGAConsole(ctx, "vm", false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the console survived the restart")
	}
	wait(t, "the VM to run again", func() bool {
		inst, _ := f.Instance("vm")
		return inst.StatusCode == api.Running
	})
	c2, err := f.OpenVGAConsole(ctx, "vm", false)
	if err != nil {
		t.Fatalf("a new console after the restart: %v", err)
	}
	c2.Close()
}

func TestVGAConsoleDeleteEnds(t *testing.T) {
	f := incustest.New()
	ctx := context.Background()
	newVM(t, f, "vm", "virtual-machine", true)
	c, _ := f.OpenVGAConsole(ctx, "vm", false)
	if err := f.SetState(ctx, "vm", api.InstanceStatePut{Action: "stop", Timeout: -1, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteInstance(ctx, "vm"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not ended")
	}
}

// Many channels at once, closed in any order, leave nothing behind.
func TestVGAConsoleChannelsRace(t *testing.T) {
	f := incustest.New()
	newVM(t, f, "vm", "virtual-machine", true)
	c, err := f.OpenVGAConsole(context.Background(), "vm", false)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a, e := linkChannel(t, c, uint8(i%4+1))
			if i%2 == 0 {
				a.Close()
				<-e
			} else {
				defer a.Close()
			}
		}(i)
	}
	wg.Wait()
	c.Close()
	wait(t, "no channel left", func() bool { return f.ConsoleChannels() == 0 && f.OpenConsoles() == 0 })
}
