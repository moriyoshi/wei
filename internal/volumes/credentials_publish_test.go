package volumes_test

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

const kubeconfigText = "apiVersion: v1\nclusters:\n- cluster:\n    server: https://kube.incus:6443\n"

func TestPublishedFilesGoIntoTheCredentialsVolumeAndAreProjected(t *testing.T) {
	r := newRig(t, "db")
	ctx := context.Background()
	if _, err := r.s.EnsureCredentials(ctx, credReq(credPassword)); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PublishCredentials(ctx, "shop", "db-credentials", map[string][]byte{"kubeconfig": []byte(kubeconfigText)}); err != nil {
		t.Fatal(err)
	}
	r.wantFile("db", "/mnt/volumes/db-credentials/kubeconfig", kubeconfigText)
	// The password the daemon made is still there, and the volume still doesn't give out contents.
	r.wantFile("db", "/mnt/volumes/db-credentials/password", credPassword)
	fl, err := r.s.Files(ctx, "shop", "db-credentials")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range fl.Files {
		found = found || f.Key == "kubeconfig"
		if f.Content != nil {
			t.Errorf("the contents of %s were returned", f.Key)
		}
	}
	if !found {
		t.Error("the volume does not list the published file")
	}
	// The same file again changes nothing; a changed one replaces it.
	if err := r.s.PublishCredentials(ctx, "shop", "db-credentials", map[string][]byte{"kubeconfig": []byte(kubeconfigText)}); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PublishCredentials(ctx, "shop", "db-credentials", map[string][]byte{"kubeconfig": []byte(kubeconfigText + "x: 1\n")}); err != nil {
		t.Fatal(err)
	}
	r.wantFile("db", "/mnt/volumes/db-credentials/kubeconfig", kubeconfigText+"x: 1\n")
	if err := r.s.PublishCredentials(ctx, "shop", "db-credentials", nil); err != nil {
		t.Errorf("nothing to publish: %v", err)
	}
}

func TestPublishedFilesAreRefusedForAVolumeThatTheCatalogDidNotMake(t *testing.T) {
	r := newRig(t, "db")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "db-credentials", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "db"}}})
	err := r.s.PublishCredentials(ctx, "shop", "db-credentials", map[string][]byte{"kubeconfig": []byte(kubeconfigText)})
	if err == nil || !strings.Contains(err.Error(), "db-credentials") || strings.Contains(err.Error(), "apiVersion") {
		t.Errorf("a person's own secret volume: %v", err)
	}
	err = r.s.PublishCredentials(ctx, "shop", "nothere-credentials", map[string][]byte{"kubeconfig": []byte("x")})
	if err == nil || !strings.Contains(err.Error(), "/volume") {
		t.Errorf("a volume that is not there: %v", err)
	}
}

// Found on a real Incus (the wei/k3s box of the e2e scenario catalog_service_k3s, in the WSL distribution): the machine that joins the credentials
// volume names it in its own Vagrantfile, so the Vagrantfile makes the volume (source "vagrantfile") before the service's machine uses it, and
// the first boot's kubeconfig was refused as "not the credentials volume that the catalog made".
func TestPublishedFilesGoIntoACredentialsVolumeThatTheVagrantfileMade(t *testing.T) {
	r := newRig(t, "db")
	ctx := context.Background()
	if errs := r.s.SyncSpec(ctx, "shop", []api.VolumeSpec{{Name: "db-credentials", Kind: api.VolumeSecret}}); len(errs) > 0 {
		t.Fatal(errs)
	}
	if _, err := r.s.EnsureCredentials(ctx, credReq(credPassword)); err != nil {
		t.Fatal(err)
	}
	if err := r.s.PublishCredentials(ctx, "shop", "db-credentials", map[string][]byte{"kubeconfig": []byte(kubeconfigText)}); err != nil {
		t.Fatalf("the Vagrantfile made the volume: %v", err)
	}
	r.wantFile("db", "/mnt/volumes/db-credentials/kubeconfig", kubeconfigText)
	// A secret volume of the Vagrantfile that no service uses is still not a place for a first boot's files.
	if errs := r.s.SyncSpec(ctx, "shop", []api.VolumeSpec{{Name: "db-credentials", Kind: api.VolumeSecret}, {Name: "other", Kind: api.VolumeSecret}}); len(errs) > 0 {
		t.Fatal(errs)
	}
	if err := r.s.PublishCredentials(ctx, "shop", "other", map[string][]byte{"kubeconfig": []byte("x")}); err == nil {
		t.Error("a Vagrantfile's secret volume that no service uses took a first boot's file")
	}
}
