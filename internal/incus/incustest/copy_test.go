package incustest_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incus/incustest"
)

// The fake copies as Incus does (instances_post.go, read in the 7.7 source): what the request does not name is kept from the source.
func TestCopyMergesTheSourcesConfigAndDevicesAndTheRequestWins(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	f.AddRemoteImage("https://images.example", "debian", "container")
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: "container"}
	if err := f.CreateInstance(ctx, api.InstancesPost{
		Name: "src",
		InstancePut: api.InstancePut{
			Config:  map[string]string{"user.a": "1", "user.b": "2", "boot.autostart": "true"},
			Devices: map[string]map[string]string{"data": {"type": "disk", "path": "/data", "source": "/s"}},
		},
	}, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.CopyInstance(ctx, "dst", "src", api.InstancePut{
		Config:  map[string]string{"user.b": "", "boot.autostart": "false"},
		Devices: map[string]map[string]string{"data": {"type": "none"}},
	}); err != nil {
		t.Fatal(err)
	}
	in, _ := f.Instance("dst")
	if in.Config["user.a"] != "1" {
		t.Errorf("a key the request did not name was not kept: %v", in.Config)
	}
	if v, ok := in.Config["user.b"]; !ok || v != "" || in.Config["boot.autostart"] != "false" {
		t.Errorf("the request did not win: %v", in.Config)
	}
	if in.Devices["data"]["type"] != "none" {
		t.Errorf("the device was not neutralised: %v", in.Devices)
	}
	if in.Config["volatile.uuid"] == "" || in.Config["volatile.uuid"] == mustCfg(t, f, "src", "volatile.uuid") {
		t.Errorf("the copy has no uuid of its own: %q", in.Config["volatile.uuid"])
	}
	// A request that names nothing leaves the device where it was: the merge, not a replacement.
	if err := f.CopyInstance(ctx, "dst2", "src", api.InstancePut{}); err != nil {
		t.Fatal(err)
	}
	in2, _ := f.Instance("dst2")
	if in2.Devices["data"]["type"] != "disk" || in2.Config["user.b"] != "2" {
		t.Errorf("an empty request did not keep the source: %v %v", in2.Config, in2.Devices)
	}
	if err := f.CopyInstance(ctx, "dst", "src", api.InstancePut{}); err == nil {
		t.Error("a copy over an instance that exists was accepted")
	}
}

func mustCfg(t *testing.T, f *incustest.Fake, name, key string) string {
	t.Helper()
	in, ok := f.Instance(name)
	if !ok {
		t.Fatalf("no instance %s", name)
	}
	return in.Config[key]
}

// A snapshot has the files its instance had when it was taken; a copy of it has those, and a later change of the instance does not reach it. An
// image made from an instance has the files too, and an instance made from the image.
func TestFilesTravelWithSnapshotsCopiesAndImages(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	f.AddRemoteImage("https://images.example", "debian", "container")
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: "container"}
	if err := f.CreateInstance(ctx, api.InstancesPost{Name: "src"}, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.SetState(ctx, "src", api.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
		t.Fatal(err)
	}
	f.SetGuestFiles("src", map[string]string{"/etc/machine-id": "abc\n", "/home/x": "one"})
	if err := f.CreateSnapshot(ctx, "src", api.InstanceSnapshotsPost{Name: "s"}); err != nil {
		t.Fatal(err)
	}
	f.SetGuestFiles("src", map[string]string{"/home/x": "two"})
	// A copy of a running instance is refused; of its snapshot it is not.
	if err := f.CopyInstance(ctx, "bad", "src", api.InstancePut{}); err == nil {
		t.Fatal("a running instance was copied")
	}
	if err := f.CopyInstance(ctx, "cp", "src/s", api.InstancePut{}); err != nil {
		t.Fatal(err)
	}
	if got := f.GuestFiles("cp")["/home/x"]; got != "one" {
		t.Errorf("the copy has %q, want what the snapshot held", got)
	}
	// Starting the copy gives it a machine id if it has none (as systemd does), and keeps one it has.
	f.SetGuestFiles("cp", map[string]string{"/etc/machine-id": ""})
	if err := f.SetState(ctx, "cp", api.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
		t.Fatal(err)
	}
	if id := strings.TrimSpace(f.GuestFiles("cp")["/etc/machine-id"]); len(id) != 32 {
		t.Errorf("no new machine id at boot: %q", id)
	}
	if err := f.SetState(ctx, "cp", api.InstanceStatePut{Action: "stop", Timeout: 5}); err != nil {
		t.Fatal(err)
	}
	fp, err := f.PublishInstance(ctx, "cp", "box/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if f.ImageFiles(fp)["/home/x"] != "one" {
		t.Errorf("the image has not the instance's files: %v", f.ImageFiles(fp))
	}
	if err := f.DeleteSnapshot(ctx, "src", "s"); err != nil {
		t.Fatal(err)
	}
	if err := f.CopyInstance(ctx, "cp2", "src/s", api.InstancePut{}); err == nil {
		t.Error("a deleted snapshot was copied")
	}
}

// `wei-agent seal` in a fake guest is the real guest.Seal: it needs the agent the provider hands out, and removes what the list says.
func TestExecOfSealRunsTheRealSealOverTheGuestsFiles(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	f.AddRemoteImage("https://images.example", "debian", "container")
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: "container"}
	if err := f.CreateInstance(ctx, api.InstancesPost{Name: "src"}, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.SetState(ctx, "src", api.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
		t.Fatal(err)
	}
	f.SetGuestFiles("src", map[string]string{"/etc/machine-id": "abc\n", "/etc/ssh/ssh_host_rsa_key": "K", "/home/x": "mine"})
	run := func() (int, string) {
		var out bytes.Buffer
		code, err := f.Exec(ctx, "src", incus.ExecSpec{Argv: []string{"/usr/local/lib/wei/wei-agent.seal", "seal"}}, incus.ExecIO{Stdout: &out, Stderr: &out})
		if err != nil {
			t.Fatal(err)
		}
		return code, out.String()
	}
	// Not the agent: nothing runs.
	if code, _ := run(); code != 127 {
		t.Errorf("a file that is not the agent ran: %d", code)
	}
	f.SetGuestFiles("src", map[string]string{"/usr/local/lib/wei/wei-agent.seal": "#!fake wei-agent linux\n"})
	if code, out := run(); code != 0 {
		t.Fatalf("seal: %d %s", code, out)
	}
	files := f.GuestFiles("src")
	if _, ok := files["/etc/ssh/ssh_host_rsa_key"]; ok {
		t.Error("the host key is still there")
	}
	if strings.TrimSpace(files["/etc/machine-id"]) != "" || files["/home/x"] != "mine" {
		t.Errorf("files after: %v", files)
	}
	if _, ok := files["/usr/local/lib/wei/wei-agent.seal"]; ok {
		t.Error("the program stayed")
	}
}
