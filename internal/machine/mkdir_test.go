package machine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	provapi "github.com/moriyoshi/wei/api"
)

func self() provapi.Owner { return provapi.Owner{UID: os.Getuid(), GID: os.Getgid()} }

func TestMkdirAllOwnedFollowsALegitimateSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "bigdisk", "src")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	// ~/src is a link to another disk, set up by the owner.
	if err := os.Symlink(real, filepath.Join(root, "src")); err != nil {
		t.Fatal(err)
	}
	if err := mkdirAllOwned(filepath.Join(root, "src", "a", "b"), self()); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(real, "a", "b")); err != nil || !st.IsDir() {
		t.Fatalf("the folder wasn't made beneath the link's target: %v", err)
	}
}

func TestMkdirAllOwnedRefusesWhereTheOwnerCouldNotCreate(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	// Someone else's uid: the directory belongs to the test user and others
	// can't write to it, so root making folders there for them is a way to
	// create files in places they can't.
	stranger := provapi.Owner{UID: os.Getuid() + 4242, GID: os.Getgid() + 4242}
	err := mkdirAllOwned(filepath.Join(root, "new"), stranger)
	if err == nil || !strings.Contains(err.Error(), "the owner (uid") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); err == nil {
		t.Error("the directory was created anyway")
	}
}

func TestMkdirAllOwnedNeverFollowsASymlinkInThePlaceOfAMissingFolder(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "victim") // doesn't exist: the link dangles
	if err := os.Symlink(victim, filepath.Join(root, "x")); err != nil {
		t.Fatal(err)
	}
	if err := mkdirAllOwned(filepath.Join(root, "x"), self()); err == nil {
		t.Error("a dangling symlink was accepted as the folder")
	}
	if err := mkdirAllOwned(filepath.Join(root, "x", "deeper"), self()); err == nil {
		t.Error("a dangling symlink was accepted as a parent")
	}
	if _, err := os.Lstat(victim); err == nil {
		t.Error("the symlink's target was created")
	}
}

func TestMkdirAllOwnedExistingIsFine(t *testing.T) {
	d := t.TempDir()
	if err := mkdirAllOwned(d, self()); err != nil {
		t.Fatal(err)
	}
	if err := mkdirAllOwned("relative/path", self()); err == nil {
		t.Error("a relative path was accepted")
	}
}
