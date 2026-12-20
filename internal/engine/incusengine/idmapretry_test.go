package incusengine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Found on a real Incus (`volumes_vagrantfile`): machines that share a volume restart one after the other to attach synced folders (raw.idmap changes the
// map), and the first to restart is refused while the other still runs with the old map. It is started again until the other has stopped for its own restart.
func TestAStartThatFindsASharedVolumeInUseWithAnotherIdMapIsTriedAgain(t *testing.T) {
	defer func(f, e time.Duration) { idmapConflictFor, idmapConflictEvery = f, e }(idmapConflictFor, idmapConflictEvery)
	idmapConflictFor, idmapConflictEvery = time.Second, time.Millisecond
	conflict := errors.New(`Failed to start device "provision-vol-shared": Failed mounting volume: Failed shifting custom storage volume "v" on storage pool "local": Idmaps of container "web" and storage volume "v" are not identical`)
	tries, told := 0, 0
	err := retrySharedVolumeIdmap(context.Background(), func() { told++ }, func() error {
		tries++
		if tries < 4 {
			return conflict
		}
		return nil
	})
	if err != nil || tries != 4 || told != 1 {
		t.Fatalf("err %v after %d tries, told %d times", err, tries, told)
	}
	// Another error is returned at once, and a conflict that does not end is returned when the time is up.
	other := errors.New("no space left")
	tries = 0
	if err := retrySharedVolumeIdmap(context.Background(), func() {}, func() error { tries++; return other }); err != other || tries != 1 {
		t.Fatalf("%v %d", err, tries)
	}
	if err := retrySharedVolumeIdmap(context.Background(), func() {}, func() error { return conflict }); !isIdmapConflict(err) {
		t.Fatalf("%v", err)
	}
}
