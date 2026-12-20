package volumes_test

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

func paramReq(files map[string]string) engine.ParametersRequest {
	req := engine.ParametersRequest{Environment: "shop", Machine: "db", Volume: "db-parameters", Files: map[string][]byte{}}
	for k, v := range files {
		req.Files[k] = []byte(v)
	}
	return req
}

// A machine's parameters volume: a secret volume that only the machine is a member of, one file for each parameter, projected into the machine,
// replaced on each up (a file the box no longer declares goes), and deleted with the machine: not with the credentials volume, which the other
// machines of the environment may share.
func TestAParametersVolumeIsTheMachinesOwnAndGoesWithIt(t *testing.T) {
	r := newRig(t, "db", "app")
	ctx := context.Background()
	if changed, err := r.s.EnsureParameters(ctx, paramReq(map[string]string{"zone": "east", "note": "one\ntwo"})); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	v, err := r.s.Get(ctx, "shop", "db-parameters")
	if err != nil || v.Kind != api.VolumeSecret || len(v.Members) != 1 || v.Members[0].Machine != "db" || v.Source != "plugin:catalog" {
		t.Fatalf("%+v %v", v, err)
	}
	r.wantFile("db", "/mnt/volumes/db-parameters/zone", "east")
	r.wantFile("db", "/mnt/volumes/db-parameters/note", "one\ntwo")
	// The same answers change nothing; another answer and a parameter that is gone are followed.
	if changed, err := r.s.EnsureParameters(ctx, paramReq(map[string]string{"zone": "east", "note": "one\ntwo"})); err != nil || changed {
		t.Fatalf("again: %v %v", changed, err)
	}
	if changed, err := r.s.EnsureParameters(ctx, paramReq(map[string]string{"zone": "west"})); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	fl, err := r.s.Files(ctx, "shop", "db-parameters")
	if err != nil || len(fl.Files) != 1 || fl.Files[0].Key != "zone" || fl.Files[0].Content != nil {
		t.Fatalf("a removed parameter's file is kept, or a secret volume shows contents: %+v %v", fl, err)
	}
	// Not a volume of another name, and not for no files.
	bad := paramReq(map[string]string{"zone": "east"})
	bad.Volume = "other"
	if _, err := r.s.EnsureParameters(ctx, bad); err == nil || !strings.Contains(err.Error(), "/volume") {
		t.Errorf("%v", err)
	}
	if _, err := r.s.EnsureParameters(ctx, paramReq(nil)); err == nil || !strings.Contains(err.Error(), "/files") {
		t.Errorf("%v", err)
	}
	// A credentials volume is not touched when the machine goes; the parameters volume is deleted. The app machine of the environment stays.
	if _, err := r.s.EnsureCredentials(ctx, credReq(credPassword)); err != nil {
		t.Fatal(err)
	}
	delete(r.h.ms, "db")
	r.s.MachineGone(ctx, "shop", "db")
	if _, err := r.s.Get(ctx, "shop", "db-parameters"); err == nil {
		t.Error("the parameters volume outlived its machine")
	}
}

// A volume of that name that a person made is not the daemon's: it is neither written to nor deleted.
func TestAParametersVolumeOfAPersonIsNeitherUsedNorDeleted(t *testing.T) {
	r := newRig(t, "db", "app")
	ctx := context.Background()
	if _, err := r.s.Create(ctx, "shop", api.VolumeRequest{Name: "db-parameters", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "app"}}}, "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.EnsureParameters(ctx, paramReq(map[string]string{"zone": "east"})); err == nil || !strings.Contains(err.Error(), "not the daemon's") {
		t.Fatalf("%v", err)
	}
	delete(r.h.ms, "db")
	r.s.MachineGone(ctx, "shop", "db")
	if _, err := r.s.Get(ctx, "shop", "db-parameters"); err != nil {
		t.Errorf("a volume that a person made was deleted with a machine: %v", err)
	}
}
