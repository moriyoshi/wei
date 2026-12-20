package volumes_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

const (
	credPassword = "Zq8Lk3VwXn7BtRd2YpMh5CsGfJa9EuT4"
	credFixed    = "a-fixed-password-1"
)

func credFiles(pw string) map[string][]byte {
	return map[string][]byte{
		"user": []byte("app"), "password": []byte(pw), "database": []byte("shop"), "host": []byte("db.incus"), "port": []byte("5432"),
		"url": []byte("postgres://app:" + pw + "@db.incus:5432/shop"),
	}
}

func credReq(pw string) engine.CredentialsRequest {
	return engine.CredentialsRequest{Environment: "shop", Machine: "db", Volume: "db-credentials", Files: credFiles(pw)}
}

func TestCredentialsMakeASecretVolumeOfTheMachineAndProjectItAsFiles(t *testing.T) {
	r := newRig(t, "db", "app")
	ctx := context.Background()
	changed, err := r.s.EnsureCredentials(ctx, credReq(credPassword))
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	v, err := r.s.Get(ctx, "shop", "db-credentials")
	if err != nil || v.Kind != api.VolumeSecret || len(v.Members) != 1 || v.Members[0].Machine != "db" {
		t.Fatalf("%+v %v", v, err)
	}
	r.wantFile("db", "/mnt/volumes/db-credentials/password", credPassword)
	r.wantFile("db", "/mnt/volumes/db-credentials/url", "postgres://app:"+credPassword+"@db.incus:5432/shop")
	eventually(t, "projected", func() string {
		ok, why, p := r.s.CredentialsProjected(ctx, "shop", "db", "db-credentials", []string{"password", "url"})
		if !ok || p != "/mnt/volumes/db-credentials" {
			return why
		}
		return ""
	})
	// A machine that is not a member has nothing.
	if ok, _, _ := r.s.CredentialsProjected(ctx, "shop", "app", "db-credentials", []string{"password"}); ok {
		t.Error("a machine that is not a member holds the credentials")
	}
	// The Vagrantfile's way for another machine to join: it is named as a member (a patch of the members here).
	if _, err := r.s.Patch(ctx, "shop", "db-credentials", api.VolumePatch{Members: []api.VolumeMemberSpec{{Machine: "db"}, {Machine: "app"}}}, "person"); err != nil {
		t.Fatal(err)
	}
	r.wantFile("app", "/mnt/volumes/db-credentials/url", "postgres://app:"+credPassword+"@db.incus:5432/shop")
	// The values are read by nobody who is not a member: the API does not return a secret volume's contents.
	if fl, err := r.s.Files(ctx, "shop", "db-credentials"); err != nil || len(fl.Files) < 5 {
		t.Errorf("%+v %v", fl, err)
	} else if b, _ := json.Marshal(fl); strings.Contains(string(b), credPassword) || fl.Files[0].Content != nil {
		t.Errorf("the contents of a secret volume were returned: %s", b)
	}
	if got := r.s.CredentialValues("shop", "db-credentials"); len(got) != 1 || got[0] != credPassword {
		t.Errorf("the values to clean from output: %d", len(got))
	}
}

func TestCredentialsAreNotMadeAgainAndAGivenPasswordReplacesOnlyWhenAsked(t *testing.T) {
	r := newRig(t, "db")
	ctx := context.Background()
	if _, err := r.s.EnsureCredentials(ctx, credReq(credPassword)); err != nil {
		t.Fatal(err)
	}
	// Another up (new made password): the volume keeps what it has.
	changed, err := r.s.EnsureCredentials(ctx, credReq("Another1Made2Password3Value4Here5"))
	if err != nil || changed {
		t.Fatalf("%v %v", changed, err)
	}
	if got := r.s.CredentialValues("shop", "db-credentials"); got[0] != credPassword {
		t.Error("the password was replaced by a later up")
	}
	// A given password, before the first boot, replaces it.
	req := credReq(credFixed)
	req.Replace = true
	if changed, err = r.s.EnsureCredentials(ctx, req); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	r.wantFile("db", "/mnt/volumes/db-credentials/password", credFixed)
	// A key a newer recipe has is added without touching the rest.
	req = credReq("Third3Made3Password3Value3Here33")
	req.Files["extra"] = []byte("1")
	if changed, err = r.s.EnsureCredentials(ctx, req); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	r.wantFile("db", "/mnt/volumes/db-credentials/extra", "1")
	r.wantFile("db", "/mnt/volumes/db-credentials/password", credFixed)
}

func TestCredentialsRefuseAVolumeOfAnotherKindAndBadInput(t *testing.T) {
	r := newRig(t, "db")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "db-credentials", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "db"}},
		Files: []api.VolumeFileRequest{{Key: "a", Content: s("1")}}})
	_, err := r.s.EnsureCredentials(ctx, credReq(credPassword))
	if err == nil || !strings.Contains(err.Error(), "db-credentials") || strings.Contains(err.Error(), credPassword) {
		t.Errorf("a config volume of the name: %v", err)
	}
	req := credReq(credPassword)
	req.Volume = "Bad Name"
	if _, err := r.s.EnsureCredentials(ctx, req); err == nil || strings.Contains(err.Error(), credPassword) {
		t.Errorf("a bad name: %v", err)
	}
	req = credReq(credPassword)
	req.Files = nil
	if _, err := r.s.EnsureCredentials(ctx, req); err == nil {
		t.Error("no files")
	}
}

func TestCredentialsAreRemovedWithTheEnvironmentLikeAnyVolume(t *testing.T) {
	r := newRig(t, "db")
	ctx := context.Background()
	if _, err := r.s.EnsureCredentials(ctx, credReq(credPassword)); err != nil {
		t.Fatal(err)
	}
	delete(r.h.ms, "db") // the machine is gone
	r.s.MachineGone(ctx, "shop", "db")
	if _, err := r.s.Get(ctx, "shop", "db-credentials"); err == nil {
		t.Error("the credentials volume outlived the last machine of its environment")
	}
	if got := r.s.CredentialValues("shop", "db-credentials"); len(got) != 0 {
		t.Error("the secret outlived its volume")
	}
}

// The password is only in the secret store: not in the logs, the change log, the volume records or the API's answers.
func TestACredentialsPasswordIsNeverLoggedShownOrKeptInTheRecords(t *testing.T) {
	for _, pw := range []string{credPassword, credFixed} {
		r := newRig(t, "db")
		ctx := context.Background()
		req := credReq(pw)
		req.Replace = pw == credFixed
		if _, err := r.s.EnsureCredentials(ctx, req); err != nil {
			t.Fatal(err)
		}
		if _, err := r.s.EnsureCredentials(ctx, req); err != nil {
			t.Fatal(err)
		}
		r.wantFile("db", "/mnt/volumes/db-credentials/password", pw)
		v, _ := r.s.Get(ctx, "shop", "db-credentials")
		list, _ := r.s.List(ctx, "shop")
		mv, _ := r.s.MachineVolumes(ctx, "shop", "db")
		chg, _ := json.Marshal(r.changes())
		api1, _ := json.Marshal([]any{v, list, mv})
		for what, blob := range map[string]string{"the change log": string(chg), "the API's answers": string(api1), "the logs": r.logs.String(), "the request's text": req.String()} {
			if strings.Contains(blob, pw) {
				t.Errorf("the password is in %s:\n%s", what, blob)
			}
		}
		if !strings.Contains(string(chg), "db-credentials") {
			t.Errorf("the change log does not say the credentials were made: %s", chg)
		}
		// The state directory keeps the values in the secret file alone.
		enc := base64.StdEncoding.EncodeToString([]byte(pw))
		enc = enc[:len(enc)-len(enc)%4-4] // a prefix that the neighbouring bytes of the JSON string do not change
		if out := grepDir(t, r.dir, pw); len(out) != 0 {
			t.Errorf("the password is in clear in these files of the state directory: %v", out)
		}
		if out := grepDir(t, r.dir, enc); len(out) != 1 || !strings.HasSuffix(out[0], "volumes-secrets.json") {
			t.Errorf("the password is in these files of the state directory: %v", out)
		}
	}
}

// grepDir lists the files under dir that contain text.
func grepDir(t *testing.T, dir, text string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), text) {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
