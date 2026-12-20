//go:build !windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Where a machine's ids aren't mapped (a privileged container, a VM), files of
// a synced folder show up in the guest with the host owner's numbers as they
// are. For the SSH user to own them it needs those very ids, and the image's
// own default account (debian, ubuntu, fedora, alpine) usually has them.
// This file makes room for the SSH user by moving that account to free ids.
//
// It is deliberately narrow. Only an ordinary account is moved (an id of at
// least 1000, within the range the distribution gives to users), only while
// it has no process, and only at the set-up that creates the SSH user: a
// machine that was set up before is never touched, and neither is root or any
// system account. Where that is not possible the SSH user gets other ids and
// says why. The accounts are edited in place rather than with usermod, because
// BusyBox (Alpine) has none, and the files are the same format everywhere.

// idDB is where the account databases live, so tests can use their own.
type idDB struct {
	passwd, group, subuid, subgid, loginDefs, lock, proc string
	// homes is the directory ordinary accounts' homes are directly under.
	homes string
	// lchown changes the owner of a file and owner reads it; tests replace them.
	lchown func(path string, uid, gid int) error
	owner  func(fi fs.FileInfo) (uid, gid int)
}

func systemIDDB() *idDB {
	return &idDB{
		passwd: "/etc/passwd", group: "/etc/group", subuid: "/etc/subuid", subgid: "/etc/subgid",
		loginDefs: "/etc/login.defs", lock: "/etc/.pwd.lock", proc: "/proc",
		homes: "/home", lchown: os.Lchown, owner: fileOwner,
	}
}

type passwdEntry struct {
	name       string
	uid, gid   int
	home       string
	lineNumber int
}

type groupEntry struct {
	name       string
	gid        int
	lineNumber int
}

// idRange is the span of ids ordinary accounts have.
type idRange struct{ min, max int }

func (r idRange) has(id int) bool { return id >= r.min && id <= r.max }

// ranges reads UID_MIN/UID_MAX and GID_MIN/GID_MAX from login.defs. The lower
// bound never goes under 1000: below it are the system accounts, whatever a
// distribution's defaults say. Without the file (Alpine) users start at 1000.
func (d *idDB) ranges() (uids, gids idRange) {
	uids, gids = idRange{1000, 60000}, idRange{1000, 60000}
	b, err := os.ReadFile(d.loginDefs)
	if err != nil {
		return
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		n, err := strconv.Atoi(f[1])
		if err != nil || n < 0 || n > 65533 {
			continue
		}
		switch f[0] {
		case "UID_MIN":
			uids.min = max(n, 1000)
		case "UID_MAX":
			uids.max = n
		case "GID_MIN":
			gids.min = max(n, 1000)
		case "GID_MAX":
			gids.max = n
		}
	}
	return
}

func readLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return strings.Split(string(b), "\n"), nil
}

func parsePasswd(lines []string) []passwdEntry {
	var out []passwdEntry
	for i, l := range lines {
		f := strings.Split(l, ":")
		if len(f) < 7 || strings.HasPrefix(l, "#") {
			continue
		}
		uid, e1 := strconv.Atoi(f[2])
		gid, e2 := strconv.Atoi(f[3])
		if e1 != nil || e2 != nil {
			continue
		}
		out = append(out, passwdEntry{name: f[0], uid: uid, gid: gid, home: f[5], lineNumber: i})
	}
	return out
}

func parseGroup(lines []string) []groupEntry {
	var out []groupEntry
	for i, l := range lines {
		f := strings.Split(l, ":")
		if len(f) < 4 || strings.HasPrefix(l, "#") {
			continue
		}
		gid, err := strconv.Atoi(f[2])
		if err != nil {
			continue
		}
		out = append(out, groupEntry{name: f[0], gid: gid, lineNumber: i})
	}
	return out
}

// busyProcess names a process that runs with the id, as user or as group.
func (d *idDB) busyProcess(uid, gid int) string {
	ents, err := os.ReadDir(d.proc)
	if err != nil {
		return "an unknown process (/proc can't be read)" // not knowing is not a reason to go ahead
	}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.proc, e.Name(), "status"))
		if err != nil {
			continue
		}
		var name string
		hit := false
		for _, l := range strings.Split(string(b), "\n") {
			f := strings.Fields(l)
			if len(f) < 2 {
				continue
			}
			switch f[0] {
			case "Name:":
				name = f[1]
			case "Uid:":
				hit = hit || (uid >= 0 && hasID(f[1:], uid))
			case "Gid:":
				hit = hit || (gid >= 0 && hasID(f[1:], gid))
			}
		}
		if hit {
			return fmt.Sprintf("%s (process %d)", name, pid)
		}
	}
	return ""
}

func hasID(fields []string, id int) bool {
	for _, f := range fields {
		if n, err := strconv.Atoi(f); err == nil && n == id {
			return true
		}
	}
	return false
}

// A move is what is decided under the lock and then carried out.
type idMove struct {
	acct     *passwdEntry // the account whose uid changes, if any
	newUID   int
	oldGID   int // the group whose gid changes, if any (-1 when none)
	newGID   int
	groupRow *groupEntry
}

// claimIDs makes the ids req asks for available to a new account, as far as it
// can be done safely, and clears from req the ones that can't be. It reports
// what it did and what it left alone, in words for the person running `up`.
func (d *idDB) claimIDs(req *api.UserRequest) (notes []string) {
	unlock, err := d.lockDB(10 * time.Second)
	if err != nil {
		req.UID, req.GID = nil, nil
		return []string{"the account database was locked by another program, so the ids were not changed: " + err.Error()}
	}
	defer unlock()

	pw, gr := d.readPasswd(), d.readGroup()
	uids, gids := d.ranges()

	var mv idMove
	mv.oldGID = -1

	if req.UID != nil {
		switch uid := *req.UID; {
		case uid == 0:
			req.UID = nil
			notes = append(notes, "uid 0 is root's; the SSH user never takes it")
		case !uids.has(uid):
			if holder := findUID(pw, uid); holder != nil {
				req.UID = nil
				notes = append(notes, fmt.Sprintf("uid %d belongs to the system account %s, which is left alone", uid, holder.name))
			}
		default:
			if holder := findUID(pw, uid); holder != nil {
				if why := d.movable(holder, uids, -1); why != "" {
					req.UID = nil
					notes = append(notes, fmt.Sprintf("uid %d belongs to the account %s, which was left alone: %s", uid, holder.name, why))
				} else {
					mv.acct = holder
				}
			}
		}
	}
	if req.GID != nil {
		switch gid := *req.GID; {
		case gid == 0:
			req.GID = nil
			notes = append(notes, "gid 0 is root's group; the SSH user never takes it")
		default:
			holder := findGID(gr, gid)
			own := findGroupNamed(gr, req.Name)
			switch {
			case holder == nil && own != nil:
				// The new account's own group exists under another number.
				req.GID = nil
				notes = append(notes, fmt.Sprintf("the group %s already exists with gid %d, not %d", req.Name, own.gid, gid))
			case holder == nil, holder.name == req.Name:
			case !gids.has(gid):
				req.GID = nil
				notes = append(notes, fmt.Sprintf("gid %d belongs to the system group %s, which is left alone", gid, holder.name))
			default:
				if why := d.groupMovable(gid, pw, mv.acct, uids); why != "" {
					if primaryOfAny(pw, gid) {
						req.GID = nil
						notes = append(notes, fmt.Sprintf("gid %d belongs to the group %s, which was left alone: %s", gid, holder.name, why))
					} else {
						// A group that is no account's own stays as it is and the
						// new account takes it as its primary group: files it makes
						// then belong to the owner's group on the host too. It has
						// passwordless sudo anyway, so the membership gives it
						// nothing new.
						notes = append(notes, fmt.Sprintf("gid %d belongs to the group %s, which was left alone (%s); it is the SSH user's primary group", gid, holder.name, why))
					}
				} else {
					mv.oldGID, mv.groupRow = gid, holder
				}
			}
		}
	}
	if mv.acct == nil && mv.oldGID < 0 {
		return notes
	}

	// New numbers: the lowest ones nobody uses as a uid or a gid, so an
	// account and its own group keep matching.
	taken := map[int]bool{}
	for _, p := range pw {
		taken[p.uid], taken[p.gid] = true, true
	}
	for _, g := range gr {
		taken[g.gid] = true
	}
	if req.UID != nil {
		taken[*req.UID] = true
	}
	if req.GID != nil {
		taken[*req.GID] = true
	}
	free := func() int {
		for n := max(uids.min, gids.min); n <= min(uids.max, gids.max); n++ {
			if !taken[n] {
				taken[n] = true
				return n
			}
		}
		return -1
	}
	if mv.acct != nil {
		if mv.newUID = free(); mv.newUID < 0 {
			req.UID = nil
			mv.acct = nil
			notes = append(notes, "there is no free uid to move the account that has the wanted one to")
		}
	}
	if mv.oldGID >= 0 {
		// An account whose uid moves along with its private group: the same number.
		if mv.acct != nil && mv.acct.gid == mv.oldGID {
			mv.newGID = mv.newUID
		} else if mv.newGID = free(); mv.newGID < 0 {
			req.GID = nil
			mv.oldGID, mv.groupRow = -1, nil
			notes = append(notes, "there is no free gid to move the group that has the wanted one to")
		}
	}
	if mv.acct == nil && mv.oldGID < 0 {
		return notes
	}
	msg, err := d.apply(&mv, pw)
	if err != nil {
		req.UID, req.GID = nil, nil
		return append(notes, "moving the account that has the wanted ids failed, and was undone as far as possible: "+err.Error())
	}
	return append(notes, msg)
}

func primaryOfAny(pw []passwdEntry, gid int) bool {
	for _, p := range pw {
		if p.gid == gid {
			return true
		}
	}
	return false
}

func findUID(pw []passwdEntry, uid int) *passwdEntry {
	for i := range pw {
		if pw[i].uid == uid {
			return &pw[i]
		}
	}
	return nil
}

func findGroupNamed(gr []groupEntry, name string) *groupEntry {
	for i := range gr {
		if gr[i].name == name {
			return &gr[i]
		}
	}
	return nil
}

func findGID(gr []groupEntry, gid int) *groupEntry {
	for i := range gr {
		if gr[i].gid == gid {
			return &gr[i]
		}
	}
	return nil
}

func (d *idDB) readPasswd() []passwdEntry {
	l, _ := readLines(d.passwd)
	return parsePasswd(l)
}

func (d *idDB) readGroup() []groupEntry {
	l, _ := readLines(d.group)
	return parseGroup(l)
}

// movable says why an account must stay where it is, or "" if it may move.
// Its home must be a directory directly under /home (or not exist), which is
// where its files are re-owned, and nothing may run as it.
func (d *idDB) movable(a *passwdEntry, uids idRange, gid int) string {
	if !uids.has(a.uid) {
		return "it is not an ordinary account"
	}
	if a.home != "" && a.home != "/nonexistent" {
		if filepath.Dir(a.home) != d.homes || filepath.Clean(a.home) != a.home {
			return fmt.Sprintf("its home directory %s is not directly under %s, so its files could not all be found", a.home, d.homes)
		}
	}
	if p := d.busyProcess(a.uid, gid); p != "" {
		return "it is in use by " + p
	}
	return ""
}

// groupMovable says why a group must stay, or "" if it may move. The accounts
// that have it as their primary group change along with it, so each must be
// movable itself (the one whose uid moves is checked already).
func (d *idDB) groupMovable(gid int, pw []passwdEntry, moving *passwdEntry, uids idRange) string {
	_, gids := d.ranges()
	if !gids.has(gid) {
		return "it is not an ordinary group"
	}
	owned := moving != nil && moving.gid == gid
	for i := range pw {
		if pw[i].gid != gid {
			continue
		}
		owned = true
		if moving != nil && pw[i].uid == moving.uid {
			continue
		}
		if why := d.movable(&pw[i], uids, gid); why != "" {
			return fmt.Sprintf("it is the primary group of %s, which cannot change: %s", pw[i].name, why)
		}
	}
	// A group that is no account's own (Ubuntu's lxd, say) may own files
	// anywhere; only the home directories of its accounts are re-owned, so
	// it stays.
	if !owned {
		return "it is not the primary group of any account, and files anywhere may belong to it"
	}
	if moving == nil || moving.gid != gid {
		if p := d.busyProcess(-1, gid); p != "" {
			return "it is in use by " + p
		}
	}
	return ""
}

// apply carries a move out: the files first, so that nothing is ever owned by
// a number that belongs to someone else, then the databases.
func (d *idDB) apply(mv *idMove, pw []passwdEntry) (string, error) {
	type remap struct {
		home           string
		uidFrom, uidTo int
		gidFrom, gidTo int
	}
	var jobs []remap
	var names []string
	for _, p := range pw {
		uidFrom, uidTo, gidFrom, gidTo := -1, -1, -1, -1
		if mv.acct != nil && p.uid == mv.acct.uid {
			uidFrom, uidTo = p.uid, mv.newUID
		}
		if mv.oldGID >= 0 && p.gid == mv.oldGID {
			gidFrom, gidTo = mv.oldGID, mv.newGID
		}
		if uidFrom < 0 && gidFrom < 0 {
			continue
		}
		names = append(names, p.name)
		if p.home != "" && p.home != "/nonexistent" {
			jobs = append(jobs, remap{p.home, uidFrom, uidTo, gidFrom, gidTo})
		}
	}
	var done []remap
	undo := func() {
		for i := len(done) - 1; i >= 0; i-- {
			j := done[i]
			_ = d.remapTree(j.home, j.uidTo, j.uidFrom, j.gidTo, j.gidFrom)
		}
	}
	for _, j := range jobs {
		if err := d.remapTree(j.home, j.uidFrom, j.uidTo, j.gidFrom, j.gidTo); err != nil {
			done = append(done, j) // what it did get through is put back too
			undo()
			return "", err
		}
		done = append(done, j)
	}
	if err := d.rewrite(mv); err != nil {
		undo()
		return "", err
	}
	var what []string
	if mv.acct != nil {
		what = append(what, fmt.Sprintf("uid %d to %d", mv.acct.uid, mv.newUID))
	}
	if mv.oldGID >= 0 {
		what = append(what, fmt.Sprintf("gid %d to %d", mv.oldGID, mv.newGID))
	}
	sort.Strings(names)
	return fmt.Sprintf("moved %s (%s) out of the way: the files in its home directory were re-owned; files elsewhere that belonged to the old number now belong to the SSH user",
		strings.Join(names, ", "), strings.Join(what, ", ")), nil
}

// remapTree changes the owner of what a home directory holds. Links are not
// followed and other file systems are not entered. Only files that have the
// old number change, so nothing is given to the wrong owner.
func (d *idDB) remapTree(root string, uidFrom, uidTo, gidFrom, gidTo int) error {
	st, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rootDev := devOf(st)
	return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if fi.IsDir() && devOf(fi) != rootDev {
			return filepath.SkipDir
		}
		uid, gid := d.owner(fi)
		if uid < 0 {
			return nil
		}
		nu, ng := uid, gid
		if uidFrom >= 0 && uid == uidFrom {
			nu = uidTo
		}
		if gidFrom >= 0 && gid == gidFrom {
			ng = gidTo
		}
		if nu == uid && ng == gid {
			return nil
		}
		return d.lchown(p, nu, ng)
	})
}

func fileOwner(fi fs.FileInfo) (int, int) {
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(sys.Uid), int(sys.Gid)
	}
	return -1, -1
}

func devOf(fi fs.FileInfo) uint64 {
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(sys.Dev)
	}
	return 0
}

// rewrite edits the databases: only the lines concerned, the rest byte for byte.
func (d *idDB) rewrite(mv *idMove) error {
	edit := func(path string, change func(l string) string) error {
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		lines := strings.Split(string(b), "\n")
		changed := false
		for i, l := range lines {
			if n := change(l); n != l {
				lines[i], changed = n, true
			}
		}
		if !changed {
			return nil
		}
		return writeFileAtomic(path, []byte(strings.Join(lines, "\n")), st.Mode().Perm())
	}
	field := func(l string, idx int, from, to int) string {
		f := strings.Split(l, ":")
		if len(f) <= idx || strings.HasPrefix(l, "#") || f[idx] != strconv.Itoa(from) {
			return l
		}
		f[idx] = strconv.Itoa(to)
		return strings.Join(f, ":")
	}
	if err := edit(d.passwd, func(l string) string {
		if mv.acct != nil {
			if f := strings.Split(l, ":"); len(f) >= 7 && f[0] == mv.acct.name && f[2] == strconv.Itoa(mv.acct.uid) {
				l = field(l, 2, mv.acct.uid, mv.newUID)
			}
		}
		if mv.oldGID >= 0 {
			l = field(l, 3, mv.oldGID, mv.newGID)
		}
		return l
	}); err != nil {
		return err
	}
	if mv.oldGID >= 0 {
		if err := edit(d.group, func(l string) string {
			if f := strings.Split(l, ":"); len(f) >= 4 && mv.groupRow != nil && f[0] == mv.groupRow.name {
				return field(l, 2, mv.oldGID, mv.newGID)
			}
			return l
		}); err != nil {
			return err
		}
	}
	// subuid and subgid are keyed by the account's name, or by its number
	// where an administrator wrote it so: only the number needs to follow.
	if mv.acct != nil {
		if err := edit(d.subuid, func(l string) string { return field(l, 0, mv.acct.uid, mv.newUID) }); err != nil {
			return err
		}
	}
	if mv.oldGID >= 0 {
		if err := edit(d.subgid, func(l string) string { return field(l, 0, mv.oldGID, mv.newGID) }); err != nil {
			return err
		}
	}
	d.relabel(d.passwd, d.group, d.subuid, d.subgid)
	return nil
}

// relabel gives the rewritten files the SELinux label they are meant to have
// (a new file in /etc gets the directory's, not passwd_file_t's), where SELinux
// is in use. Best effort: without restorecon there is nothing to do. Only the
// real account files are relabelled, never a test's.
func (d *idDB) relabel(paths ...string) {
	tool, err := lookTool("restorecon")
	if err != nil || d.passwd != "/etc/passwd" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			_, _ = runCmd(ctx, 10*time.Second, tool, "-F", p)
		}
	}
}

// lockDB takes the lock useradd, passwd and cloud-init take around the
// account files (lckpwdf), so an account is not created while one is moved.
func (d *idDB) lockDB(wait time.Duration) (func(), error) {
	f, err := os.OpenFile(d.lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0})
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EACCES) || time.Now().After(deadline) {
			f.Close()
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}
