package incusengine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
)

func lxcBox(t *testing.T) []byte {
	var rootfs bytes.Buffer
	gz := gzip.NewWriter(&rootfs)
	tw := tar.NewWriter(gz)
	body := "box\n"
	tw.WriteHeader(&tar.Header{Name: "rootfs/etc/hostname", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write([]byte(body))
	tw.Close()
	gz.Close()
	var out bytes.Buffer
	gz = gzip.NewWriter(&out)
	tw = tar.NewWriter(gz)
	meta := `{"provider":"lxc"}`
	tw.WriteHeader(&tar.Header{Name: "metadata.json", Mode: 0o644, Size: int64(len(meta)), Typeflag: tar.TypeReg})
	tw.Write([]byte(meta))
	tw.WriteHeader(&tar.Header{Name: "rootfs.tar.gz", Mode: 0o644, Size: int64(rootfs.Len()), Typeflag: tar.TypeReg})
	tw.Write(rootfs.Bytes())
	tw.Close()
	gz.Close()
	return out.Bytes()
}

func TestBoxesFromUploadsAndPackaging(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	data := lxcBox(t)
	up, err := r.st.PutUpload(bytes.NewReader(data), 1<<30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	// A wrong checksum is refused and adds nothing.
	op := r.wait(r.eng.AddBox(ctx, api.BoxAdd{Name: "team/web", Upload: up.ID, ChecksumSHA256: strings.Repeat("0", 64)}))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "checksum") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "team/web", Version: "1", Upload: up.ID, ChecksumSHA256: hex.EncodeToString(sum[:])}))
	boxes, err := r.eng.ListBoxes(ctx)
	if err != nil || len(boxes) != 1 || boxes[0].Name != "team/web" || boxes[0].Version != "1" || boxes[0].Type != api.MachineContainer {
		t.Fatalf("%+v %v", boxes, err)
	}
	if _, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "team/web", Version: "1", Upload: up.ID}); err == nil {
		t.Error("added the same box twice without force")
	}
	if _, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "team/vm", Type: api.MachineVM, Upload: up.ID}); err == nil {
		t.Error("a VM box from an lxc archive was accepted")
	}

	// A machine from the local box, then packaged into a new one.
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Box = "team/web"; m.BoxVersion = "1" }))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if _, err := r.eng.Package(ctx, "shop", "web", api.PackageRequest{Box: "mine"}); err == nil {
		t.Error("packaged a running machine")
	}
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Package(ctx, "shop", "web", api.PackageRequest{Box: "mine"}))
	if _, err := r.eng.Package(ctx, "shop", "web", api.PackageRequest{Box: "mine"}); err == nil {
		t.Error("packaged over an existing box")
	}
	boxes, _ = r.eng.ListBoxes(ctx)
	if len(boxes) != 2 {
		t.Fatalf("%+v", boxes)
	}
	// Removal works by ID and touches only our images.
	r.inc.SeedImage("f00dfeedf00d0000", "users/own", "container", nil)
	for _, b := range boxes {
		r.ok(r.eng.RemoveBox(ctx, b.ID))
	}
	if _, ok := r.inc.Image("f00dfeedf00d0000"); !ok {
		t.Error("an image that isn't ours was removed")
	}
	if _, err := r.eng.RemoveBox(ctx, "f00dfeedf00d"); err == nil {
		t.Error("removed an image that isn't a box")
	}
}

// A box file compressed with zstd (what `incus image export` writes, or a Vagrant box packed with zstd) is added like a gzip one; one
// whose zstd window is over the 128 MiB bound is refused by the operation, naming the window, and adds nothing.
func TestBoxFromAZstdUpload(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	var img bytes.Buffer
	zw, err := zstd.NewWriter(&img)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, e := range []struct{ name, body string }{{"metadata.yaml", "architecture: x86_64\n"}, {"rootfs/etc/hostname", "box\n"}} {
		tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(e.body))
	}
	tw.Close()
	zw.Close()
	up, err := r.st.PutUpload(bytes.NewReader(img.Bytes()), 1<<30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "team/zst", Version: "1", Upload: up.ID}))
	boxes, err := r.eng.ListBoxes(ctx)
	if err != nil || len(boxes) != 1 || boxes[0].Name != "team/zst" {
		t.Fatalf("%+v %v", boxes, err)
	}

	big, err := r.st.PutUpload(bytes.NewReader([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 18 << 3, 0x01, 0x00, 0x00}), 1<<30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	op := r.wait(r.eng.AddBox(ctx, api.BoxAdd{Name: "team/wide", Version: "1", Upload: big.ID}))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "window is larger than the 128 MiB") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if boxes, _ := r.eng.ListBoxes(ctx); len(boxes) != 1 {
		t.Fatalf("%+v", boxes)
	}
}

func TestBoxFromURLAndFromAnImageServer(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	data := lxcBox(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }))
	defer srv.Close()
	_ = srv // box.Fetch uses its own client; the real URL path is covered in package box.
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud"}))
	boxes, _ := r.eng.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].Name != "images:debian/13/cloud" {
		t.Fatalf("%+v", boxes)
	}
	if _, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "evil:thing"}); err == nil {
		t.Error("an unknown image server was accepted")
	}
	if _, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "plain"}); err == nil {
		t.Error("a box without a source was accepted")
	}
	// A machine whose box wasn't added says so.
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Box = "never/added" }))
	op := r.wait(r.eng.Up(ctx, "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "box add") {
		t.Errorf("%s %q", op.Status, op.Error)
	}
}

func TestReloadAppliesSpecChanges(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.IncusConfig = map[string]string{"limits.processes": "100"}
	}))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if m := r.machine("shop", "web"); m.SpecPending {
		t.Fatal("pending right after up")
	}
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) {
		m.CPUs, m.MemoryMiB = 2, 512
		m.IncusConfig = map[string]string{"limits.nofile": "200"}
	}))
	if m := r.machine("shop", "web"); !m.SpecPending {
		t.Fatal("a changed spec is not reported as pending")
	}
	// `up` on a running machine doesn't touch it; `reload` does.
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	inst, _ := r.inc.Instance(r.machine("shop", "web").Instance)
	if inst.Config["limits.cpu"] != "" {
		t.Error("up applied configuration to a running machine")
	}
	r.ok(r.eng.Reload(ctx, "shop", upReq()))
	inst, _ = r.inc.Instance(r.machine("shop", "web").Instance)
	if inst.Config["limits.cpu"] != "2" || inst.Config["limits.memory"] != "512MiB" || inst.Config["limits.nofile"] != "200" {
		t.Errorf("%v", inst.Config)
	}
	if _, stale := inst.Config["limits.processes"]; stale {
		t.Error("a key removed from incus_config stayed")
	}
	if m := r.machine("shop", "web"); m.SpecPending || m.State != api.StateRunning {
		t.Errorf("%+v", m)
	}
}

func TestOnlyAndRunPolicies(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	never := shellProv("never", "echo never", func(p *api.ShellProvisioner) { p.Run = api.RunNever })
	always := shellProv("always", "echo always", func(p *api.ShellProvisioner) { p.Run = api.RunAlways })
	once := shellProv("once", "echo once")
	r.put("shop", machineSpec("web", func(m *api.MachineSpec) { m.Provisioners = []api.ProvisionerSpec{never, always, once} }))
	ran := func(op api.Operation) string {
		var s []string
		for _, n := range []string{"never", "always", "once"} {
			if r.output(op.ID, n) != "" {
				s = append(s, n)
			}
		}
		return strings.Join(s, ",")
	}
	if got := ran(r.ok(r.eng.Up(ctx, "shop", upReq()))); got != "always,once" {
		t.Errorf("first up ran %q", got)
	}
	if got := ran(r.ok(r.eng.Up(ctx, "shop", upReq()))); got != "always" {
		t.Errorf("second up ran %q", got)
	}
	if got := ran(r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{}))); got != "always,once" {
		t.Errorf("provision ran %q", got)
	}
	if got := ran(r.ok(r.eng.Provision(ctx, "shop", api.ProvisionRequest{Only: []string{"never"}}))); got != "never" {
		t.Errorf("only=never ran %q", got)
	}
	req := upReq()
	req.Provision = api.ProvisionNever
	if got := ran(r.ok(r.eng.Up(ctx, "shop", req))); got != "" {
		t.Errorf("provision never ran %q", got)
	}
}

func TestWatchersSeeEveryChangeAfterReconnects(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	s, _ := r.eng.WatchState(ctx)
	defer s.Close()
	if _, err := s.Next(ctx); err != nil {
		t.Fatal(err)
	}
	r.inc.Disconnect() // lose the event stream
	time.Sleep(50 * time.Millisecond)
	r.inc.Seed(seedOurs("shop", "web"))
	deadline := time.After(10 * time.Second)
	for {
		nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ev, err := s.Next(nctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == api.StateKindEnvironment && ev.Environment.Machines[0].State == api.StateRunning {
			return
		}
		select {
		case <-deadline:
			t.Fatal("the machine created while the stream was down never showed up")
		default:
		}
	}
}

var _ = box.PropManaged

// What the engine can't honour is refused when the spec is stored, with
// pointers, and nothing is stored.
func TestPutEnvironmentRefusesSpecsTheEngineCannotHonour(t *testing.T) {
	r := newRig(t)
	bad := machineSpec("web", func(m *api.MachineSpec) {
		m.Box = "evil:debian"
		fp := api.NewForwardedPort(80, 17000) // the rig reserves 17000
		m.Networks = []api.NetworkSpec{{Forwarded: &fp}}
	})
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1, GID: 1}, Machines: []api.MachineSpec{bad}}
	_, err := r.eng.PutEnvironment(context.Background(), "shop", spec)
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid {
		t.Fatalf("%v", err)
	}
	got := map[string]bool{}
	for _, f := range ee.Fields {
		got[f.Pointer] = true
	}
	if !got["/machines/0/box"] || !got["/machines/0/networks/0/host"] {
		t.Errorf("pointers: %v", ee.Fields)
	}
	if _, err := r.eng.GetEnvironment(context.Background(), "shop"); err == nil {
		t.Error("a refused spec was stored")
	}
}

// A box added from an image the user already has must not take the image over:
// its properties stay, and removing the box (or replacing it with force) takes
// off only the name this daemon gave it.
func TestBoxOnAnImageTheUserAlreadyHasLeavesItAlone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	fp, err := r.inc.RemoteFingerprint(ctx, incus.ImageRef{Server: "https://images.linuxcontainers.org", Alias: "debian/13/cloud", Type: "container"})
	if err != nil {
		t.Fatal(err)
	}
	r.inc.SeedImage(fp, "my/debian", "container", map[string]string{"user.note": "mine"})
	assertUntouched := func(when string) {
		t.Helper()
		img, ok := r.inc.Image(fp)
		if !ok {
			t.Fatalf("%s: the user's image was deleted", when)
		}
		if len(img.Properties) != 1 || img.Properties["user.note"] != "mine" {
			t.Fatalf("%s: the user's image was changed: %v", when, img.Properties)
		}
		if a, err := r.inc.FindImage(ctx, "my/debian", "container"); err != nil || a.Fingerprint != fp {
			t.Fatalf("%s: the user's alias is gone: %v", when, err)
		}
	}

	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud"}))
	assertUntouched("after add")
	boxes, _ := r.eng.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].Name != "images:debian/13/cloud" || boxes[0].ID != boxID(fp) {
		t.Fatalf("the adopted image isn't listed as a box: %+v", boxes)
	}
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", Force: true}))
	assertUntouched("after force")

	r.ok(r.eng.RemoveBox(ctx, boxes[0].ID))
	assertUntouched("after remove")
	if boxes, _ = r.eng.ListBoxes(ctx); len(boxes) != 0 {
		t.Errorf("the box is still listed: %+v", boxes)
	}
}

// An image we made is deleted with its box, unless something else still names
// it.
func TestRemovingABoxKeepsAnImageSomethingElseNames(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud"}))
	boxes, _ := r.eng.ListBoxes(ctx)
	if len(boxes) != 1 {
		t.Fatalf("%+v", boxes)
	}
	imgs, _ := r.inc.ListImages(ctx)
	fp := imgs[0].Fingerprint
	if err := r.inc.CreateAlias(ctx, "users/keep", fp, "container", ""); err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.RemoveBox(ctx, boxes[0].ID))
	if _, ok := r.inc.Image(fp); !ok {
		t.Fatal("an image the user gave their own alias was deleted with the box")
	}

	// With no other alias it goes.
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", Force: true}))
	if err := r.inc.DeleteAlias(ctx, "users/keep"); err != nil {
		t.Fatal(err)
	}
	boxes, _ = r.eng.ListBoxes(ctx)
	r.ok(r.eng.RemoveBox(ctx, boxes[0].ID))
	if _, ok := r.inc.Image(fp); ok {
		t.Error("the box's own image was left behind")
	}
}

// A box URL's credentials and query string are used to download and then
// forgotten: they appear in no event, no stored parameter and no error.
func TestBoxURLSecretsAreNeverStored(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	const raw = "https://user:hunter2@127.0.0.1:1/box.tar.gz?token=SECRET"
	op := r.wait(r.eng.AddBox(ctx, api.BoxAdd{Name: "team/web", URL: raw}))
	if op.Status != api.OpFailed {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	all := op.Error + r.steps(op.ID)
	recs, _ := r.st.LoadOperations()
	for _, rec := range recs {
		all += string(rec.Params) + rec.Operation.Error
	}
	if strings.Contains(all, "SECRET") || strings.Contains(all, "hunter2") {
		t.Errorf("secrets leaked: %q", all)
	}
	if !strings.Contains(all, "127.0.0.1:1/box.tar.gz") {
		t.Errorf("the redacted URL should still say what was downloaded: %q", all)
	}
}

func TestInterruptedBoxAddSaysItCantContinue(t *testing.T) {
	r := newRig(t)
	id := r.plantRunning(api.ActionBoxAdd, "", nil, api.BoxAdd{Name: "team/web", URL: "https://127.0.0.1:1/box"}, nil)
	got := r.waitID(id)
	if got.Status != api.OpFailed || !strings.Contains(got.Error, "run it again") {
		t.Fatalf("%s: %q", got.Status, got.Error)
	}
}

func unifiedImage(t *testing.T, extra ...tar.Header) []byte {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	write := func(h tar.Header, body string) {
		h.Mode, h.Size = 0o644, int64(len(body))
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		tw.WriteHeader(&h)
		tw.Write([]byte(body))
	}
	write(tar.Header{Name: "metadata.yaml"}, "architecture: x86_64\n")
	write(tar.Header{Name: "rootfs/etc/hostname"}, "box\n")
	for _, h := range extra {
		write(h, "")
	}
	tw.Close()
	gz.Close()
	return out.Bytes()
}

// An image that is already in Incus's format reaches Incus only after the
// checks a converted box gets.
func TestUnifiedUploadsAreCheckedBeforeImport(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	add := func(name string, data []byte) api.Operation {
		up, err := r.st.PutUpload(bytes.NewReader(data), 1<<30, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return r.wait(r.eng.AddBox(ctx, api.BoxAdd{Name: api.BoxName(name), Upload: up.ID}))
	}
	if op := add("team/good", unifiedImage(t, tar.Header{Name: "rootfs/dev/null", Typeflag: tar.TypeChar})); op.Status != api.OpSucceeded {
		t.Fatalf("a good image: %s %q", op.Status, op.Error)
	}
	imgs, _ := r.inc.ListImages(ctx)
	if len(imgs) != 1 {
		t.Fatalf("%d images", len(imgs))
	}
	for name, h := range map[string]tar.Header{
		"team/escape":  {Name: "rootfs/../../etc/cron.d/x"},
		"team/symlink": {Name: "rootfs/d", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
	} {
		data := unifiedImage(t, h)
		if name == "team/symlink" {
			data = unifiedImage(t, h, tar.Header{Name: "rootfs/d/passwd"})
		}
		op := add(name, data)
		if op.Status != api.OpFailed {
			t.Errorf("%s: %s %q", name, op.Status, op.Error)
		}
	}
	if imgs, _ := r.inc.ListImages(ctx); len(imgs) != 1 {
		t.Errorf("an unsafe image was imported: %d images", len(imgs))
	}
}

func TestBoxNeedsFreeDiskSpace(t *testing.T) {
	r := newRig(t, func(o *Options) { o.FreeSpace = func(string) (uint64, error) { return 1 << 20, nil } })
	ctx := context.Background()
	up, err := r.st.PutUpload(bytes.NewReader(lxcBox(t)), 1<<30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	op := r.wait(r.eng.AddBox(ctx, api.BoxAdd{Name: "team/web", Upload: up.ID}))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "free disk space") {
		t.Fatalf("%s %q", op.Status, op.Error)
	}
	if imgs, _ := r.inc.ListImages(ctx); len(imgs) != 0 {
		t.Error("something was imported")
	}
}
