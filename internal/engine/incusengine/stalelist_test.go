package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/incus"
)

// An image server publishes a newer image than the one Incus's own (older)
// copy of its list has. We name the newest one, and Incus, which has no such
// image, is asked again by name: the machine is made from what Incus knows.
func TestUpFromAnImageNewerThanIncusListKnows(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	remote := box.Remotes["images"].URL
	known, err := r.inc.RemoteFingerprint(ctx, incus.ImageRef{Server: remote, Alias: "debian/13/cloud", Type: "container"})
	if err != nil {
		t.Fatal(err)
	}
	r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.inc.SetRemoteImage(remote, "debian/13/cloud", "container", strings.Repeat("d", 64))
	r.inc.SetIncusImageList(remote, "debian/13/cloud", "container", known)
	r.put("ordinary", machineSpec("m"))
	r.ok(r.eng.Up(ctx, "ordinary", upReq()))
	if got := r.baseImage2("ordinary", "m"); got != known {
		t.Fatalf("base image %q, want the one Incus knows, %s", got, known)
	}
}

// The release is new to Incus altogether: the error says that its list is old
// and that waiting helps.
func TestUpFromAnImageIncusListLacksSaysSo(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	remote := box.Remotes["images"].URL
	r.addedBox("images:debian/13/cloud", api.MachineContainer)
	r.inc.SetRemoteImage(remote, "debian/13/cloud", "container", strings.Repeat("d", 64))
	r.inc.SetIncusImageList(remote, "debian/13/cloud", "container", "")
	r.put("ordinary", machineSpec("m"))
	op := r.wait(r.eng.Up(ctx, "ordinary", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "try again later") || !strings.Contains(op.Error, "up to an hour") {
		t.Fatalf("%+v", op)
	}
}

// box add records the image Incus really downloaded, so the box is that image.
func TestAddBoxRecordsTheImageIncusDownloaded(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	remote := box.Remotes["images"].URL
	known, err := r.inc.RemoteFingerprint(ctx, incus.ImageRef{Server: remote, Alias: "debian/13/cloud", Type: "container"})
	if err != nil {
		t.Fatal(err)
	}
	r.inc.SetRemoteImage(remote, "debian/13/cloud", "container", strings.Repeat("d", 64))
	r.inc.SetIncusImageList(remote, "debian/13/cloud", "container", known)
	b := r.addedBox("images:debian/13/cloud", api.MachineContainer)
	if b.ID != boxID(known) {
		t.Fatalf("box id %s, want the image Incus downloaded (%s)", b.ID, boxID(known))
	}
}
