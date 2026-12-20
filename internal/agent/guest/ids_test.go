//go:build !windows

package guest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// idRig is a fake machine's account files, /proc and homes. Ownership is kept
// in a map (by file name) so the tests need no root.
type idRig struct {
	t      *testing.T
	d      *idDB
	dir    string
	owners map[string][2]int
	chowns []string
}

func newIDRig(t *testing.T, passwd, group string) *idRig {
	t.Helper()
	dir := t.TempDir()
	r := &idRig{t: t, dir: dir, owners: map[string][2]int{}}
	r.d = &idDB{
		passwd: filepath.Join(dir, "passwd"), group: filepath.Join(dir, "group"),
		subuid: filepath.Join(dir, "subuid"), subgid: filepath.Join(dir, "subgid"),
		loginDefs: filepath.Join(dir, "login.defs"), lock: filepath.Join(dir, "pwd.lock"),
		proc: filepath.Join(dir, "proc"), homes: filepath.Join(dir, "home"),
		lchown: func(p string, uid, gid int) error {
			r.chowns = append(r.chowns, p)
			r.owners[filepath.Base(p)] = [2]int{uid, gid}
			return nil
		},
		owner: func(fi fs.FileInfo) (int, int) {
			if o, ok := r.owners[fi.Name()]; ok {
				return o[0], o[1]
			}
			return 0, 0
		},
	}
	for _, d := range []string{"proc", "home"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.write("passwd", strings.ReplaceAll(passwd, "/home/", dir+"/home/"))
	r.write("group", group)
	return r
}

func (r *idRig) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *idRig) read(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), r.dir, "")
}

// home makes a home directory with a few files owned by uid:gid.
func (r *idRig) home(name string, uid, gid int) {
	r.t.Helper()
	h := filepath.Join(r.dir, "home", name)
	if err := os.MkdirAll(filepath.Join(h, ".ssh"), 0o700); err != nil {
		r.t.Fatal(err)
	}
	for _, f := range []string{".ssh/authorized_keys", ".profile"} {
		if err := os.WriteFile(filepath.Join(h, f), []byte("x"), 0o600); err != nil {
			r.t.Fatal(err)
		}
		r.owners[filepath.Base(f)+"."+name] = [2]int{uid, gid}
	}
	_ = filepath.WalkDir(h, func(p string, e fs.DirEntry, err error) error {
		r.owners[e.Name()] = [2]int{uid, gid}
		return nil
	})
}

// process pretends a process runs as uid:gid.
func (r *idRig) process(pid int, name string, uid, gid int) {
	r.t.Helper()
	dir := filepath.Join(r.dir, "proc", strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	u, g := strconv.Itoa(uid), strconv.Itoa(gid)
	st := "Name:\t" + name + "\nUid:\t" + u + "\t" + u + "\t" + u + "\t" + u + "\nGid:\t" + g + "\t" + g + "\t" + g + "\t" + g + "\n"
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(st), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func ptr(n int) *int { return &n }

const debianPasswd = "root:x:0:0:root:/root:/bin/bash\n" +
	"daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\n" +
	"nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n" +
	"debian:x:1000:1000:Debian:/home/debian:/bin/bash\n"
const debianGroup = "root:x:0:\ndaemon:x:1:\nusers:x:100:\nsudo:x:27:debian\ndebian:x:1000:\nnogroup:x:65534:\n"

// The common case: the image's own account has the ids the folder's owner has.
// It moves, with its group and its files, and nothing else changes.
func TestClaimIDsMovesTheImagesDefaultAccount(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	r.home("debian", 1000, 1000)
	r.write("subuid", "debian:100000:65536\n1000:200000:65536\n")
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), GID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID == nil || *req.UID != 1000 || req.GID == nil || *req.GID != 1000 {
		t.Fatalf("the ids were given up: %v %v: %v", req.UID, req.GID, notes)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "debian") || !strings.Contains(notes[0], "uid 1000 to 1001") || !strings.Contains(notes[0], "gid 1000 to 1001") {
		t.Errorf("%q", notes)
	}
	if got := r.read("passwd"); got != strings.Replace(debianPasswd, "debian:x:1000:1000:Debian:/home/debian:", "debian:x:1001:1001:Debian:/home/debian:", 1) {
		t.Errorf("passwd:\n%s", got)
	}
	if got := r.read("group"); got != strings.Replace(debianGroup, "debian:x:1000:", "debian:x:1001:", 1) {
		t.Errorf("group:\n%s", got)
	}
	if got := r.read("subuid"); got != "debian:100000:65536\n1001:200000:65536\n" {
		t.Errorf("subuid (by number follows, by name stays):\n%s", got)
	}
	for _, f := range []string{"debian", ".ssh", "authorized_keys", ".profile"} {
		if r.owners[f] != [2]int{1001, 1001} {
			t.Errorf("%s is owned by %v", f, r.owners[f])
		}
	}
}

// Only the numbers that are wanted move: an owner uid without a gid clash
// leaves the group alone, and the other way round.
func TestClaimIDsMovesOnlyWhatIsWanted(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	r.home("debian", 1000, 1000)
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID == nil || len(notes) != 1 {
		t.Fatalf("%v %q", req.UID, notes)
	}
	if got := r.read("passwd"); !strings.Contains(got, "debian:x:1001:1000:") {
		t.Errorf("the account's group changed too:\n%s", got)
	}
	if got := r.read("group"); got != debianGroup {
		t.Errorf("group:\n%s", got)
	}
	if r.owners["debian"] != [2]int{1001, 1000} {
		t.Errorf("home owner %v", r.owners["debian"])
	}
}

// Ids nobody has are simply kept; nothing is touched.
func TestClaimIDsLeavesFreeIDsAlone(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	req := &api.UserRequest{Name: "vagrant", UID: ptr(2000), GID: ptr(2000), TakeIDs: true}
	if notes := r.d.claimIDs(req); len(notes) != 0 || *req.UID != 2000 || *req.GID != 2000 {
		t.Fatalf("%q %v", notes, req)
	}
	if r.read("passwd") != strings.ReplaceAll(debianPasswd, "/home/", "/home/") || len(r.chowns) != 0 {
		t.Error("something changed")
	}
}

// Root and the system accounts are never moved, and the new account never gets
// root's ids: it makes do with ids of its own and says why.
func TestClaimIDsNeverTouchesRootOrSystemAccounts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		uid, gid int
		want     string
	}{
		{"root", 0, 0, "root"},
		{"daemon", 1, 1, "system"},
		{"users group", 2000, 100, "system group users"},
		{"nobody", 65534, 65534, "system"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newIDRig(t, debianPasswd, debianGroup)
			before := r.read("passwd") + r.read("group")
			req := &api.UserRequest{Name: "vagrant", UID: ptr(tc.uid), GID: ptr(tc.gid), TakeIDs: true}
			notes := r.d.claimIDs(req)
			if tc.uid != 2000 && req.UID != nil {
				t.Errorf("uid %d was kept", tc.uid)
			}
			if req.GID != nil {
				t.Errorf("gid %d was kept", tc.gid)
			}
			if !strings.Contains(strings.Join(notes, "\n"), tc.want) {
				t.Errorf("%q", notes)
			}
			if r.read("passwd")+r.read("group") != before || len(r.chowns) != 0 {
				t.Error("the databases or files changed")
			}
		})
	}
}

// An account something runs as is not pulled from under it.
func TestClaimIDsLeavesAnAccountInUse(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	r.home("debian", 1000, 1000)
	r.process(412, "systemd", 1000, 1000)
	before := r.read("passwd") + r.read("group")
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), GID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID != nil || req.GID != nil {
		t.Errorf("ids were kept: %v %v", req.UID, req.GID)
	}
	if j := strings.Join(notes, "\n"); !strings.Contains(j, "in use by systemd (process 412)") {
		t.Errorf("%q", notes)
	}
	if r.read("passwd")+r.read("group") != before || len(r.chowns) != 0 {
		t.Error("something changed")
	}
}

// What can't be told is not assumed to be idle.
func TestClaimIDsWithoutProcCannotMove(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	if err := os.RemoveAll(r.d.proc); err != nil {
		t.Fatal(err)
	}
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), TakeIDs: true}
	r.d.claimIDs(req)
	if req.UID != nil {
		t.Error("the account was moved without knowing whether it is in use")
	}
}

// An account whose home isn't where its files can all be found stays.
func TestClaimIDsLeavesAnAccountWithAnOddHome(t *testing.T) {
	r := newIDRig(t, strings.Replace(debianPasswd, "/home/debian", "/srv/debian", 1), debianGroup)
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID != nil || !strings.Contains(strings.Join(notes, ""), "not directly under") {
		t.Errorf("%v %q", req.UID, notes)
	}
}

// The group is only moved if the accounts that have it as primary group can be.
func TestClaimIDsLeavesAGroupWhoseMemberCannotMove(t *testing.T) {
	r := newIDRig(t, debianPasswd+"svc:x:1500:1000::/home/svc:/bin/sh\n", debianGroup)
	r.process(77, "svcd", 1500, 1500)
	req := &api.UserRequest{Name: "vagrant", GID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.GID != nil || !strings.Contains(strings.Join(notes, ""), "primary group of svc") || r.read("group") != debianGroup {
		t.Errorf("%v %q", req.GID, notes)
	}
}

// Ubuntu's image: the account is 1000:1001 and the group with 1000 is lxd, no
// account's own. The uid moves; the group stays (files outside the home may
// carry it) and becomes the new account's primary group, so what it writes into
// a synced folder belongs to the owner's group on the host.
func TestClaimIDsKeepsAGroupThatIsNoAccountsOwn(t *testing.T) {
	r := newIDRig(t, "root:x:0:0:root:/root:/bin/bash\nubuntu:x:1000:1001:Ubuntu:/home/ubuntu:/bin/bash\n",
		"root:x:0:\nlxd:x:1000:ubuntu\nubuntu:x:1001:\n")
	r.home("ubuntu", 1000, 1001)
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), GID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID == nil || req.GID == nil || *req.GID != 1000 {
		t.Fatalf("uid %v gid %v: %q", req.UID, req.GID, notes)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "lxd, which was left alone (it is not the primary group of any account") {
		t.Errorf("%q", notes)
	}
	if got := r.read("group"); !strings.Contains(got, "lxd:x:1000:ubuntu\n") {
		t.Errorf("group:\n%s", got)
	}
	if got := r.read("passwd"); !strings.Contains(got, "ubuntu:x:1002:1001:") {
		t.Errorf("passwd:\n%s", got)
	}
	if r.owners["ubuntu"] != [2]int{1002, 1001} {
		t.Errorf("home %v", r.owners["ubuntu"])
	}
}

// Moving a different account's number never lands on a number in use, as a uid
// or a gid.
func TestClaimIDsChoosesAFreeNumber(t *testing.T) {
	r := newIDRig(t, debianPasswd+"a:x:1001:1002::/home/a:/bin/sh\nb:x:1002:1002::/home/b:/bin/sh\n", debianGroup+"x:x:1003:\ny:x:1004:\n")
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), GID: ptr(1000), TakeIDs: true}
	r.d.claimIDs(req)
	if got := r.read("passwd"); !strings.Contains(got, "debian:x:1005:1005:") {
		t.Errorf("%s", got)
	}
}

// Alpine: no login.defs, no gshadow, no sub ids; the same files, the same move.
func TestClaimIDsOnAlpine(t *testing.T) {
	r := newIDRig(t, "root:x:0:0:root:/root:/bin/ash\nalpine:x:1000:1000:Linux User,,,:/home/alpine:/bin/ash\n",
		"root:x:0:root\nwheel:x:10:root,alpine\nalpine:x:1000:alpine\n")
	r.home("alpine", 1000, 1000)
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), GID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID == nil || req.GID == nil || len(notes) != 1 {
		t.Fatalf("%v %v %q", req.UID, req.GID, notes)
	}
	if got := r.read("group"); !strings.Contains(got, "alpine:x:1001:alpine\n") || !strings.Contains(got, "wheel:x:10:root,alpine\n") {
		t.Errorf("%s", got)
	}
}

// login.defs can only widen the range upwards from 1000: its lower bound never
// reaches the system accounts.
func TestIDRangesNeverIncludeSystemIDs(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	r.write("login.defs", "# x\nUID_MIN\t500\nUID_MAX 40000\nGID_MIN 100\nGID_MAX\t40000\n")
	u, g := r.d.ranges()
	if u != (idRange{1000, 40000}) || g != (idRange{1000, 40000}) {
		t.Errorf("%v %v", u, g)
	}
}

// Files are re-owned before the databases change, and put back if that fails
// part way, so no file is left owned by a number that is someone else's, and
// the databases are not touched.
func TestClaimIDsUndoesTheFilesWhenReowningFails(t *testing.T) {
	r := newIDRig(t, debianPasswd, debianGroup)
	r.home("debian", 1000, 1000)
	before := r.read("passwd") + r.read("group")
	real := r.d.lchown
	calls := 0
	r.d.lchown = func(p string, uid, gid int) error {
		calls++
		if calls == 3 {
			return errors.New("read-only file system")
		}
		return real(p, uid, gid)
	}
	req := &api.UserRequest{Name: "vagrant", UID: ptr(1000), GID: ptr(1000), TakeIDs: true}
	notes := r.d.claimIDs(req)
	if req.UID != nil || req.GID != nil || !strings.Contains(strings.Join(notes, ""), "read-only file system") {
		t.Errorf("%v %v %q", req.UID, req.GID, notes)
	}
	for _, f := range []string{"debian", ".ssh", "authorized_keys", ".profile"} {
		if r.owners[f] != [2]int{1000, 1000} {
			t.Errorf("%s is owned by %v", f, r.owners[f])
		}
	}
	if r.read("passwd")+r.read("group") != before {
		t.Error("the databases changed")
	}
}
