package incusengine

import (
	"bytes"
	"context"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/isoinspect/isoinspecttest"
	"github.com/moriyoshi/wei/internal/winbox"
	"github.com/moriyoshi/wei/internal/winbox/winboxtest"
	"github.com/moriyoshi/wei/internal/winbox/winbuild"
)

func winReq(t *testing.T, r *rig) (api.WindowsBoxCreate, api.WindowsISO) {
	t.Helper()
	up, err := r.st.PutUpload(bytes.NewReader([]byte(isoinspecttest.Magic+" x")), 1<<20, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	disc := isoinspecttest.Disc()
	return api.WindowsBoxCreate{Upload: up.ID, Edition: "1", Name: "win", AcceptLicence: true, LicenceSHA256: isoinspect.TextSHA256(isoinspecttest.LicenceText)}, *disc
}

// The real builder refuses, before any operation exists, a request that doesn't
// agree to fetching the drivers when they aren't on this computer, naming the field.
func TestCreateWindowsBoxNeedsAgreementToFetchDrivers(t *testing.T) {
	r := newRig(t)
	req, disc := winReq(t, r)
	_, err := r.eng.CreateWindowsBox(context.Background(), req, disc)
	ee, ok := engine.AsError(err)
	if !ok || ee.Kind != engine.KindInvalid || len(ee.Fields) != 1 || ee.Fields[0].Pointer != "/fetch_drivers" {
		t.Fatalf("%#v", err)
	}
	if ops := r.ops.List("", 10); len(ops) != 0 {
		t.Fatalf("an operation was started: %v", ops)
	}
}

// The installation machine of a build is a machine of the environment "winbuild"
// for the screen feature, and only a machine the builder made.
func TestBuildMachineIsOnlyOneOfTheBuilders(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	mk := func(name string, cfg map[string]string) {
		req := iapi.InstancesPost{Name: name, Type: iapi.InstanceTypeVM}
		req.Config = cfg
		if err := r.inc.CreateInstance(ctx, req, incus.ImageRef{Empty: true}, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.inc.SetState(ctx, name, iapi.InstanceStatePut{Action: "start"}); err != nil {
			t.Fatal(err)
		}
	}
	mk("provision-winbuild-1234", map[string]string{winbuild.KeyBuild: "1234"})
	mk("somebody-elses", map[string]string{})
	infos, err := r.eng.ScreenInfos(ctx, winbox.BuildEnvironment, "provision-winbuild-1234")
	if err != nil || len(infos) == 0 || infos[0].Kind != api.ScreenConsole || !infos[0].Available {
		t.Fatalf("%+v %v", infos, err)
	}
	for _, name := range []string{"somebody-elses", "nothing-here"} {
		if _, err := r.eng.ScreenInfos(ctx, winbox.BuildEnvironment, name); err == nil {
			t.Errorf("%s: a console of a machine that is not an installation machine", name)
		}
	}
	// an environment that is not ours is not affected
	if _, err := r.eng.ScreenInfos(ctx, "no-such-env", "provision-winbuild-1234"); err == nil {
		t.Errorf("another environment's name reached the machine")
	}
}

// The ISO is deleted after a successful build unless the request says keep it.
func TestUploadedISOIsDeletedAfterTheBuildUnlessKept(t *testing.T) {
	for _, keep := range []bool{false, true} {
		b := &winboxtest.Fake{}
		r := newRig(t, func(o *Options) { o.WindowsBuilder = b })
		req, disc := winReq(t, r)
		req.KeepISO = keep
		op := r.wait(r.eng.CreateWindowsBox(context.Background(), req, disc))
		if op.Status != api.OpSucceeded {
			t.Fatalf("%+v", op)
		}
		if got := r.st.HasUpload(string(req.Upload)); got != keep {
			t.Errorf("keep=%v: the upload is there = %v", keep, got)
		}
	}
}

func TestUploadedISOStaysAfterAFailedBuild(t *testing.T) {
	b := &winboxtest.Fake{FailAt: "install"}
	r := newRig(t, func(o *Options) { o.WindowsBuilder = b })
	req, disc := winReq(t, r)
	op := r.wait(r.eng.CreateWindowsBox(context.Background(), req, disc))
	if op.Status != api.OpFailed {
		t.Fatalf("%+v", op)
	}
	if !r.st.HasUpload(string(req.Upload)) {
		t.Errorf("the ISO was deleted although the build failed: the next try would need a second upload")
	}
}

func TestCreateWindowsBoxWithABuilder(t *testing.T) {
	b := &winboxtest.Fake{}
	r := newRig(t, func(o *Options) { o.WindowsBuilder = b })
	req, disc := winReq(t, r)
	op := r.wait(r.eng.CreateWindowsBox(context.Background(), req, disc))
	if op.Status != api.OpSucceeded || op.Action != api.ActionBoxCreate {
		t.Fatalf("%+v", op)
	}
	runs := b.Runs()
	if len(runs) != 4 || runs[0].ISOBytes == 0 {
		t.Fatalf("the builder was not given the stored upload: %+v", runs)
	}
}
