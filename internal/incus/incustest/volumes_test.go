package incustest_test

import (
	"context"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incus/incustest"
)

// A host in a container (the e2e podman environment) can't mount a security.shifted volume: Incus fails the device when the instance
// starts or when it is added to a running one, with this message. The fake does the same unless it is told the host can.
func TestShiftedVolumeFailsToStartWithoutIdmappedMounts(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	f.AddRemoteImage("https://images.example", "debian", "container")
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: "container"}
	if err := f.CreateInstance(ctx, api.InstancesPost{Name: "c1", Type: "container"}, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.CreateStorageVolume(ctx, "default", api.StorageVolumesPost{Name: "v", Type: "custom", ContentType: "filesystem",
		StorageVolumePut: api.StorageVolumePut{Config: map[string]string{"security.shifted": "true"}}}); err != nil {
		t.Fatal(err)
	}
	inst, etag, err := f.GetInstance(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	put := inst.Writable()
	put.Devices["vol"] = map[string]string{"type": "disk", "pool": "default", "source": "v", "path": "/mnt/v"}
	if err := f.UpdateInstance(ctx, "c1", put, etag); err != nil {
		t.Fatalf("a stopped instance takes the device: %v", err)
	}
	err = f.SetState(ctx, "c1", api.InstanceStatePut{Action: "start", Timeout: -1})
	if err == nil || !strings.Contains(err.Error(), "Required idmapping abilities not available") {
		t.Fatalf("start: %v", err)
	}
	f.SetIdmappedMounts(true)
	if err := f.SetState(ctx, "c1", api.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
		t.Fatalf("with idmapped mounts: %v", err)
	}
}

// Found on a real Incus (`volumes_vagrantfile`): a volume that a running container has mounted with its id map can't be mounted for a container whose
// raw.idmap differs, until the first one stops.
func TestAVolumeMountedByARunningContainerWithAnotherIdMapKeepsAnotherFromStarting(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	f.AddRemoteImage("https://images.example", "debian", "container")
	img := incus.ImageRef{Server: "https://images.example", Protocol: "simplestreams", Alias: "debian", Type: "container"}
	if err := f.CreateStorageVolume(ctx, "default", api.StorageVolumesPost{Name: "v", Type: "custom", ContentType: "filesystem"}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		if err := f.CreateInstance(ctx, api.InstancesPost{Name: n, Type: "container"}, img, nil); err != nil {
			t.Fatal(err)
		}
		inst, etag, err := f.GetInstance(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		put := inst.Writable()
		put.Devices["vol"] = map[string]string{"type": "disk", "pool": "default", "source": "v", "path": "/mnt/v"}
		if err := f.UpdateInstance(ctx, n, put, etag); err != nil {
			t.Fatal(err)
		}
	}
	start := func(n string) error { return f.SetState(ctx, n, api.InstanceStatePut{Action: "start", Timeout: -1}) }
	if err := start("a"); err != nil {
		t.Fatal(err)
	}
	inst, etag, _ := f.GetInstance(ctx, "b")
	put := inst.Writable()
	put.Config["raw.idmap"] = "both 1000 1000"
	if err := f.UpdateInstance(ctx, "b", put, etag); err != nil {
		t.Fatal(err)
	}
	if err := start("b"); err == nil || !strings.Contains(err.Error(), "are not identical") {
		t.Fatalf("b with another map while a runs: %v", err)
	}
	if err := f.SetState(ctx, "a", api.InstanceStatePut{Action: "stop", Timeout: -1, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := start("b"); err != nil {
		t.Fatalf("once a has stopped: %v", err)
	}
}
