package incusengine

import (
	"context"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
)

// packagedCompression packages the halted machine "web" as the box "mine/web" and says how its image was compressed.
func packagedCompression(t *testing.T, r *rig) string {
	t.Helper()
	ctx := context.Background()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	r.ok(r.eng.Halt(ctx, "shop", api.StoppingRequest{}))
	r.ok(r.eng.Package(ctx, "shop", "web", api.PackageRequest{Box: "mine/web"}))
	img, err := r.inc.FindImage(ctx, box.LocalAlias("mine/web", "", api.MachineContainer), "container")
	if err != nil || img == nil {
		t.Fatalf("the box's image: %v, %v", img, err)
	}
	got, made := r.inc.PublishedCompression(img.Fingerprint)
	if !made {
		t.Fatal("the box's image was not made from an instance")
	}
	return got
}

// `package` compresses the box's image with zstd, as the catalog's builds do (JOURNAL.md, 2026-12-28).
func TestPackageCompressesTheBoxWithZstd(t *testing.T) {
	if got := packagedCompression(t, newRig(t)); got != "zstd" {
		t.Errorf("the box's image was made with compression %q, want zstd", got)
	}
}

// A host without the zstd program still gets its box, stored as it is.
func TestPackageStoresTheBoxAsItIsWhereThereIsNoZstd(t *testing.T) {
	r := newRig(t)
	r.inc.SetNoCompressor("zstd")
	if got := packagedCompression(t, r); got != "none" {
		t.Errorf("the box's image was made with compression %q, want none", got)
	}
}
