package vagrantfile

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // zones also where the computer has no zone database
	"unicode"
	"unicode/utf8"
)

// hostCall answers the host calls of the built-in Ruby (Host.call in Ruby): the
// prelude sends JSON arrays and evals the answers, which are Ruby source:
// [true, value] or [false, "ErrnoName or Class", "message"].
func (b *builtinRun) hostCall(op string, in []byte) ([]byte, error) {
	if op == "result" {
		b.mu.Lock()
		b.result = append([]byte(nil), in...)
		b.mu.Unlock()
		return nil, nil
	}
	fn := hostOps[op]
	if fn == nil {
		return []byte(lit([]any{false, "NotImplementedError", "no host call " + op})), nil
	}
	args, err := decodeArgs(in)
	if err != nil {
		return []byte(lit([]any{false, "ArgumentError", err.Error()})), nil
	}
	v, err := fn(b, args)
	if err != nil {
		var re *rubyError
		if errors.As(err, &re) {
			return []byte(lit([]any{false, re.class, re.msg})), nil
		}
		return []byte(lit([]any{false, errnoName(err), errDetail(err)})), nil
	}
	return []byte(lit([]any{true, v})), nil
}

// rubyError is an error with the Ruby class that the prelude raises for it.
type rubyError struct{ class, msg string }

func (e *rubyError) Error() string { return e.msg }

func rbErr(class, format string, a ...any) error {
	return &rubyError{class, fmt.Sprintf(format, a...)}
}

// errnoName is the name of the Errno class for an error: "Errno::ENOENT" is
// "ENOENT". Other errors are a RuntimeError.
func errnoName(err error) string {
	var en syscall.Errno
	if errors.As(err, &en) {
		if n, ok := errnoNames[en]; ok {
			return "Errno::" + n
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "Errno::ENOENT"
	case errors.Is(err, fs.ErrPermission):
		return "Errno::EACCES"
	case errors.Is(err, fs.ErrExist):
		return "Errno::EEXIST"
	}
	return "RuntimeError"
}

var errnoNames = map[syscall.Errno]string{
	syscall.ENOENT: "ENOENT", syscall.EACCES: "EACCES", syscall.EEXIST: "EEXIST", syscall.ENOTDIR: "ENOTDIR",
	syscall.EISDIR: "EISDIR", syscall.EPERM: "EPERM", syscall.EINVAL: "EINVAL", syscall.ENOTEMPTY: "ENOTEMPTY",
	syscall.ELOOP: "ELOOP", syscall.EXDEV: "EXDEV", syscall.ENOSPC: "ENOSPC", syscall.EPIPE: "EPIPE",
}

// decodeArgs reads the JSON array of a call. Numbers are int64 when they are
// whole, strings that are not valid UTF-8 come as {"$bin": hex}.
func decodeArgs(in []byte) ([]any, error) {
	if len(bytes.TrimSpace(in)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	a, ok := v.([]any)
	if !ok {
		return nil, errors.New("the arguments of a host call are an array")
	}
	return fixArgs(a).([]any), nil
}

func fixArgs(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case []any:
		for i := range x {
			x[i] = fixArgs(x[i])
		}
		return x
	case map[string]any:
		if h, ok := x["$bin"].(string); ok && len(x) == 1 {
			b, _ := hex.DecodeString(h)
			return string(b)
		}
		for k := range x {
			x[k] = fixArgs(x[k])
		}
		return x
	}
	return v
}

func argStr(a []any, i int) string {
	if i < len(a) {
		if s, ok := a[i].(string); ok {
			return s
		}
	}
	return ""
}

func argInt(a []any, i int) int {
	if i < len(a) {
		if n, ok := a[i].(int64); ok {
			return int(n)
		}
	}
	return 0
}

func argList(a []any, i int) []string {
	var out []string
	if i < len(a) {
		if l, ok := a[i].([]any); ok {
			for _, x := range l {
				if s, ok := x.(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func argMap(a []any, i int) map[string]any {
	if i < len(a) {
		if m, ok := a[i].(map[string]any); ok {
			return m
		}
	}
	return nil
}

type opFn func(b *builtinRun, a []any) (any, error)

var hostOps map[string]opFn

func init() {
	hostOps = map[string]opFn{
		"lib":           opLib,
		"cruby_has":     opCrubyHas,
		"note_missing":  opNoteMissing,
		"glob":          opGlob,
		"stat":          opStat,
		"realpath":      opRealpath,
		"yaml_load":     opYAMLLoad,
		"yaml_tokenize": opYAMLTokenize,
		"is_word":       opIsWord,
		"setcwd":        opSetCwd,
		"access":        opAccess,
		"inspect_str":   opInspectStr,
		"json_parse":    opJSONParse,
		"run":           opRun,
		"hostname":      opHostname,
		"sleep":         opSleep,
		"userinfo":      opUserinfo,
		"digest":        opDigest,
		"platform":      func(b *builtinRun, a []any) (any, error) { return platform(), nil },
		"tz":            opTZ,
		"mktime":        opMktime,
		"readlink":      opReadlink,
		"chmod":         opChmod,
		"utime":         opUtime,
		"symlink":       opSymlink,
		"random":        opRandom,
		"nproc":         func(b *builtinRun, a []any) (any, error) { return int64(runtime.NumCPU()), nil },
		"fnmatch":       opFnmatch,
		"uname":         opUname,
		"ifaddrs":       opIfaddrs,
	}
}

// ------------------------------------------------------------------ libraries

func opNoteMissing(b *builtinRun, a []any) (any, error) {
	b.noteMissing(argStr(a, 0))
	return nil, nil
}

func opCrubyHas(b *builtinRun, a []any) (any, error) {
	return crubyHas(argStr(a, 0), argStr(a, 1), argStr(a, 2)), nil
}

func opHostname(b *builtinRun, a []any) (any, error) {
	h, err := os.Hostname()
	return h, err
}

func opSleep(b *builtinRun, a []any) (any, error) {
	var d time.Duration
	switch x := a[0].(type) {
	case int64:
		d = time.Duration(x) * time.Second
	case float64:
		d = time.Duration(x * float64(time.Second))
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-b.ctx.Done():
	}
	return int64(d.Round(time.Second) / time.Second), nil
}

func opUserinfo(b *builtinRun, a []any) (any, error) {
	var u *user.User
	var err error
	if id := argStr(a, 0); id != "" {
		u, err = user.LookupId(id)
	} else {
		u, err = user.Current()
	}
	if err != nil {
		return nil, nil
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return []any{u.Username, int64(uid), int64(gid), u.HomeDir, u.Name}, nil
}

func opDigest(b *builtinRun, a []any) (any, error) {
	var h hash.Hash
	switch argStr(a, 0) {
	case "md5":
		h = md5.New()
	case "sha1":
		h = sha1.New()
	case "sha256":
		h = sha256.New()
	case "sha384":
		h = sha512.New384()
	case "sha512":
		h = sha512.New()
	default:
		return nil, rbErr("RuntimeError", "unknown digest %q", argStr(a, 0))
	}
	h.Write([]byte(argStr(a, 1)))
	return h.Sum(nil), nil
}

// opTZ is the offset in seconds east of UTC of the local time zone at a time, and its name.
// location is the time zone that the Ruby program's TZ names ("" is the computer's own).
func location(name string) (*time.Location, error) {
	name = strings.TrimPrefix(name, ":")
	if name == "" {
		return time.Local, nil
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc, nil
	}
	// A POSIX zone without daylight saving time: "JST-9", "EST5".
	i := 0
	for i < len(name) && (name[i] >= 'A' && name[i] <= 'Z' || name[i] >= 'a' && name[i] <= 'z') {
		i++
	}
	if i >= 3 {
		rest := name[i:]
		sign := -1 // POSIX: positive is west of Greenwich
		if strings.HasPrefix(rest, "-") {
			sign, rest = 1, rest[1:]
		} else if strings.HasPrefix(rest, "+") {
			rest = rest[1:]
		}
		h, m := rest, "0"
		if k := strings.IndexByte(rest, ':'); k >= 0 {
			h, m = rest[:k], rest[k+1:]
		}
		hn, err1 := strconv.Atoi(h)
		mn, err2 := strconv.Atoi(m)
		if err1 == nil && err2 == nil && hn < 24 && mn < 60 {
			return time.FixedZone(name[:i], sign*(hn*3600+mn*60)), nil
		}
	}
	return nil, &rubyError{"NotImplementedError", "the time zone " + name + " is not known to the built-in Ruby"}
}

// opTZ: [offset, abbreviation, daylight saving time] of a moment in the zone TZ names.
func opTZ(b *builtinRun, a []any) (any, error) {
	loc, err := location(argStr(a, 0))
	if err != nil {
		return nil, err
	}
	t := time.Unix(int64(argInt(a, 1)), 0).In(loc)
	name, off := t.Zone()
	return []any{int64(off), name, t.IsDST()}, nil
}

// opMktime: the moment of a civil time, given as seconds as if it were in UTC, in the zone TZ names.
func opMktime(b *builtinRun, a []any) (any, error) {
	loc, err := location(argStr(a, 0))
	if err != nil {
		return nil, err
	}
	c := time.Unix(int64(argInt(a, 1)), 0).UTC()
	return time.Date(c.Year(), c.Month(), c.Day(), c.Hour(), c.Minute(), c.Second(), 0, loc).Unix(), nil
}

func opGlob(b *builtinRun, a []any) (any, error) {
	base := b.abs(argStr(a, 1))
	res := glob(base, argList(a, 0), argInt(a, 2))
	out := make([]any, len(res))
	for i, r := range res {
		out[i] = r
	}
	return out, nil
}

func opRealpath(b *builtinRun, a []any) (any, error) {
	p, err := filepath.EvalSymlinks(b.abs(argStr(a, 0)))
	if err != nil {
		return nil, err
	}
	return filepath.Abs(p)
}

func opReadlink(b *builtinRun, a []any) (any, error) { return os.Readlink(b.abs(argStr(a, 0))) }

func opChmod(b *builtinRun, a []any) (any, error) {
	b.commit("chmod")
	return nil, os.Chmod(b.abs(argStr(a, 0)), os.FileMode(argInt(a, 1)))
}

func opUtime(b *builtinRun, a []any) (any, error) {
	b.commit("utime")
	at := time.Unix(int64(argInt(a, 1)), int64(argInt(a, 2)))
	mt := time.Unix(int64(argInt(a, 3)), int64(argInt(a, 4)))
	return nil, os.Chtimes(b.abs(argStr(a, 0)), at, mt)
}

func opSymlink(b *builtinRun, a []any) (any, error) {
	b.commit("symlink")
	return nil, os.Symlink(argStr(a, 0), b.abs(argStr(a, 1)))
}

// opStat is [size, mode, mtime sec, mtime nsec, atime sec, atime nsec, ctime sec, ctime nsec,
// uid, gid, ino, dev, nlink, blocks, blksize] or nil; a=[path, follow].
func opStat(b *builtinRun, a []any) (any, error) {
	var fi os.FileInfo
	var err error
	if argInt(a, 1) != 0 {
		fi, err = os.Stat(b.abs(argStr(a, 0)))
	} else {
		fi, err = os.Lstat(b.abs(argStr(a, 0)))
	}
	if err != nil {
		return nil, err
	}
	mode := uint32(fi.Mode().Perm())
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		mode |= syscall.S_IFLNK
	case fi.IsDir():
		mode |= syscall.S_IFDIR
	case fi.Mode()&os.ModeNamedPipe != 0:
		mode |= syscall.S_IFIFO
	case fi.Mode()&os.ModeSocket != 0:
		mode |= syscall.S_IFSOCK
	case fi.Mode()&os.ModeCharDevice != 0:
		mode |= syscall.S_IFCHR
	case fi.Mode()&os.ModeDevice != 0:
		mode |= syscall.S_IFBLK
	default:
		mode |= syscall.S_IFREG
	}
	if fi.Mode()&os.ModeSetuid != 0 {
		mode |= syscall.S_ISUID
	}
	if fi.Mode()&os.ModeSetgid != 0 {
		mode |= syscall.S_ISGID
	}
	if fi.Mode()&os.ModeSticky != 0 {
		mode |= syscall.S_ISVTX
	}
	res := []any{fi.Size(), int64(mode), fi.ModTime().Unix(), int64(fi.ModTime().Nanosecond())}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		res = append(res, st.Atim.Sec, st.Atim.Nsec, st.Ctim.Sec, st.Ctim.Nsec, int64(st.Uid), int64(st.Gid),
			int64(st.Ino), int64(st.Dev), int64(st.Nlink), st.Blocks, int64(st.Blksize))
	} else {
		res = append(res, fi.ModTime().Unix(), int64(0), fi.ModTime().Unix(), int64(0), int64(0), int64(0),
			int64(0), int64(0), int64(1), int64(0), int64(4096))
	}
	return res, nil
}

// ------------------------------------------------------------------ commands

// opRun runs a program as the user who runs the CLI. a = [mode, command, env, dir, stdin, options]:
// mode "system" (the output goes where the Vagrantfile's goes), "capture" (stdout and stderr
// come back), "backtick" (stdout comes back); command is a String (shell rules as Ruby's)
// or an Array of the program and its arguments. The answer is [exit status or nil, signal or nil,
// pid, stdout, stderr].
func opRun(b *builtinRun, a []any) (any, error) {
	mode := argStr(a, 0)
	b.commit("run")
	var cmd *exec.Cmd
	switch c := a[1].(type) {
	case string:
		if shellNeeded(c) {
			cmd = exec.CommandContext(b.ctx, "/bin/sh", "-c", c)
		} else {
			f := strings.Fields(c)
			if len(f) == 0 {
				return []any{nil, nil, int64(0), "", ""}, rbErr("Errno::ENOENT", "%s", c)
			}
			cmd = exec.CommandContext(b.ctx, f[0], f[1:]...)
		}
	case []any:
		var argv []string
		for _, x := range c {
			s, _ := x.(string)
			argv = append(argv, s)
		}
		if len(argv) == 0 {
			return nil, rbErr("ArgumentError", "wrong number of arguments (given 0, expected 1+)")
		}
		cmd = exec.CommandContext(b.ctx, argv[0], argv[1:]...)
	default:
		return nil, rbErr("TypeError", "no implicit conversion into String")
	}
	// Look the program up in the PATH of the Vagrantfile's environment.
	env := append([]string(nil), b.env...)
	if m := argMap(a, 2); m != nil {
		if m["$clear"] == true {
			env = nil
		}
		for k, v := range m {
			if k == "$clear" {
				continue
			}
			env = removeEnv(env, k)
			if s, ok := v.(string); ok {
				env = append(env, k+"="+s)
			}
		}
	}
	cmd.Env = env
	if len(cmd.Args) > 0 && !strings.Contains(cmd.Args[0], "/") {
		if p, err := lookPath(cmd.Args[0], env, argStr(a, 3)); err == nil {
			cmd.Path = p
		} else {
			return nil, rbErr("Errno::ENOENT", "%s", cmd.Args[0])
		}
	}
	cmd.Dir = argStr(a, 3)
	if s, ok := a[4].(string); ok {
		cmd.Stdin = strings.NewReader(s)
	} else {
		cmd.Stdin = b.o.Stdin
	}
	var stdout, stderr bytes.Buffer
	switch mode {
	case "system":
		cmd.Stdout = b.out
		cmd.Stderr = b.errW()
		// `system("server &")`: the shell ends, the server keeps the pipe; don't wait for it.
		cmd.WaitDelay = 500 * time.Millisecond
	case "backtick":
		cmd.Stdout = &stdout
		cmd.Stderr = b.errW()
	default:
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
	}
	if o := argMap(a, 5); o != nil && o["err_to_out"] == true {
		cmd.Stderr = cmd.Stdout
	}
	err := cmd.Run()
	pid := int64(0)
	if cmd.Process != nil {
		pid = int64(cmd.Process.Pid)
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		return []any{int64(0), nil, pid, stdout.Bytes(), stderr.Bytes()}, nil
	case errors.As(err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return []any{nil, int64(ws.Signal()), pid, stdout.Bytes(), stderr.Bytes()}, nil
		}
		return []any{int64(ee.ExitCode()), nil, pid, stdout.Bytes(), stderr.Bytes()}, nil
	case b.ctx.Err() != nil:
		return nil, b.ctx.Err()
	default:
		name := cmd.Args[0]
		var pe *fs.PathError
		if errors.As(err, &pe) && errors.Is(pe.Err, fs.ErrPermission) {
			return nil, rbErr("Errno::EACCES", "%s", name)
		}
		return nil, rbErr("Errno::ENOENT", "%s", name)
	}
}

func removeEnv(env []string, k string) []string {
	out := env[:0:0]
	for _, e := range env {
		if !strings.HasPrefix(e, k+"=") {
			out = append(out, e)
		}
	}
	return out
}

func lookPath(name string, env []string, dir string) (string, error) {
	path := ""
	for _, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			path = e[5:]
		}
	}
	for _, d := range filepath.SplitList(path) {
		if d == "" {
			d = "."
		}
		if !filepath.IsAbs(d) && dir != "" {
			d = filepath.Join(dir, d)
		}
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// shellNeeded says whether Ruby passes a command string to the shell: when it has a
// meta character or starts with a shell keyword or builtin.
func shellNeeded(c string) bool {
	if strings.ContainsAny(c, "*?{}[]<>()~&|\\$;'`\"\n#=%") {
		return true
	}
	f := strings.Fields(c)
	if len(f) == 0 {
		return false
	}
	switch f[0] {
	case "exit", "cd", "export", "unset", "set", "ulimit", "umask", "wait", "eval", "exec", "if", "for", "while", "case", "until", ".", ":", "source", "alias", "read", "shift", "trap", "times", "type", "command", "test", "[":
		return true
	}
	return false
}

var _ = io.EOF
var _ = utf8.RuneError

func opRandom(b *builtinRun, a []any) (any, error) {
	n := argInt(a, 0)
	if n < 0 || n > 1<<20 {
		return nil, rbErr("ArgumentError", "negative string size (or size too big)")
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// opFnmatch is File.fnmatch(pattern, path, flags) for the flags that matter: FNM_PATHNAME (2),
// FNM_DOTMATCH (4), FNM_CASEFOLD (8), FNM_EXTGLOB (16), FNM_NOESCAPE (1).
func opFnmatch(b *builtinRun, a []any) (any, error) {
	pat, p, flags := argStr(a, 0), argStr(a, 1), argInt(a, 2)
	pats := []string{pat}
	if flags&16 != 0 {
		pats = expandBraces(pat)
	}
	if flags&8 != 0 {
		p = strings.ToLower(p)
	}
	for _, q := range pats {
		if flags&8 != 0 {
			q = strings.ToLower(q)
		}
		if fnmatch(q, p, flags) {
			return true, nil
		}
	}
	return false, nil
}

func fnmatch(pat, p string, flags int) bool {
	pathname := flags&2 != 0
	dot := flags&4 != 0
	if !pathname {
		if strings.HasPrefix(p, ".") && !dot && !strings.HasPrefix(pat, ".") {
			return false
		}
		return matchStar(pat, p)
	}
	ps := strings.Split(pat, "/")
	xs := strings.Split(p, "/")
	var rec func(i, j int) bool
	rec = func(i, j int) bool {
		if i == len(ps) {
			return j == len(xs)
		}
		if ps[i] == "**" && i+1 < len(ps) {
			for k := j; k <= len(xs); k++ {
				if rec(i+1, k) {
					return true
				}
				if k < len(xs) && strings.HasPrefix(xs[k], ".") && !dot {
					break
				}
			}
			return false
		}
		if j == len(xs) {
			return false
		}
		if strings.HasPrefix(xs[j], ".") && !dot && !strings.HasPrefix(ps[i], ".") {
			return false
		}
		ok, err := path.Match(ps[i], xs[j])
		return err == nil && ok && rec(i+1, j+1)
	}
	return rec(0, 0)
}

// matchStar matches without FNM_PATHNAME: * and ? match "/" too.
func matchStar(pat, s string) bool {
	px, sx := 0, 0
	nextPx, nextSx := -1, -1
	for px < len(pat) || sx < len(s) {
		if px < len(pat) {
			switch c := pat[px]; c {
			case '*':
				nextPx, nextSx = px, sx+1
				px++
				continue
			case '?':
				if sx < len(s) {
					px++
					sx++
					continue
				}
			case '[':
				if sx < len(s) {
					end := strings.IndexByte(pat[px+1:], ']')
					if end >= 0 {
						ok, err := path.Match(pat[px:px+end+2], s[sx:sx+1])
						if err == nil && ok {
							px += end + 2
							sx++
							continue
						}
					}
				}
			case '\\':
				if px+1 < len(pat) && sx < len(s) && pat[px+1] == s[sx] {
					px += 2
					sx++
					continue
				}
			default:
				if sx < len(s) && s[sx] == c {
					px++
					sx++
					continue
				}
			}
		}
		if nextSx > 0 && nextSx <= len(s) {
			px, sx = nextPx, nextSx
			continue
		}
		return false
	}
	return true
}

func opUname(b *builtinRun, a []any) (any, error) {
	var u syscall.Utsname
	if err := syscall.Uname(&u); err != nil {
		return nil, err
	}
	str := func(f [65]int8) string {
		var b []byte
		for _, c := range f {
			if c == 0 {
				break
			}
			b = append(b, byte(c))
		}
		return string(b)
	}
	return []any{str(u.Sysname), str(u.Nodename), str(u.Release), str(u.Version), str(u.Machine)}, nil
}

func opIfaddrs(b *builtinRun, a []any) (any, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []any
	for _, ad := range addrs {
		if n, ok := ad.(*net.IPNet); ok {
			out = append(out, n.IP.String())
		}
	}
	if out == nil {
		out = []any{}
	}
	return out, nil
}

// opIsWord says whether a character is a word character ([[:word:]]): a letter, a mark, a digit,
// a connector punctuation (_).
func opIsWord(b *builtinRun, a []any) (any, error) {
	r, _ := utf8.DecodeRuneInString(argStr(a, 0))
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || unicode.Is(unicode.Pc, r), nil
}

// errDetail is what follows "No such file or directory - " in Ruby's message for a failed system
// call: the path (or "(from, to)"), not Go's wording.
func errDetail(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Path
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return "(" + le.Old + ", " + le.New + ")"
	}
	return err.Error()
}

// opInspectStr is String#inspect for a String with bytes outside of printable ASCII: how CRuby
// writes it (a UTF-8 String keeps the characters that Unicode prints and writes the rest as \uXXXX;
// a binary String writes every byte over 0x7f as \xXX).
func opInspectStr(b *builtinRun, a []any) (any, error) {
	s := argStr(a, 0)
	binary := len(a) > 1 && a[1] == true
	var sb strings.Builder
	sb.WriteByte('"')
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n <= 1 || binary && r >= 0x80 {
			fmt.Fprintf(&sb, "\\x%02X", s[i])
			i++
			continue
		}
		next := byte(0)
		if i+n < len(s) {
			next = s[i+n]
		}
		switch {
		case r == '"':
			sb.WriteString("\\\"")
		case r == '\\':
			sb.WriteString("\\\\")
		case r == '#' && (next == '{' || next == '$' || next == '@'):
			sb.WriteString("\\#")
		case r == '\n':
			sb.WriteString("\\n")
		case r == '\r':
			sb.WriteString("\\r")
		case r == '\t':
			sb.WriteString("\\t")
		case r == '\f':
			sb.WriteString("\\f")
		case r == '\v':
			sb.WriteString("\\v")
		case r == '\b':
			sb.WriteString("\\b")
		case r == '\a':
			sb.WriteString("\\a")
		case r == 0x1b:
			sb.WriteString("\\e")
		case r == 0x7f && binary:
			sb.WriteString("\\x7F")
		case r == 0x7f:
			sb.WriteString("\\u007F")
		case r < 0x80 && r >= 0x20:
			sb.WriteRune(r)
		case r >= 0x80 && crubyPrintable(r):
			sb.WriteRune(r)
		case binary:
			fmt.Fprintf(&sb, "\\x%02X", r)
		case r > 0xffff:
			fmt.Fprintf(&sb, "\\u{%X}", r)
		default:
			fmt.Fprintf(&sb, "\\u%04X", r)
		}
		i += n
	}
	sb.WriteByte('"')
	return sb.String(), nil
}

// crubyPrintable says whether Ruby's inspect leaves a character as it is (Onigmo's [[:print:]]:
// graphic characters and the spaces).
func crubyPrintable(r rune) bool {
	return unicode.IsPrint(r) || unicode.Is(unicode.Zs, r)
}

// opSetCwd tells Go that the Ruby program changed its working directory.
func opSetCwd(b *builtinRun, a []any) (any, error) {
	b.cwd = argStr(a, 0)
	return nil, nil
}

// opAccess is access(2): can this process read (4), write (2) or run (1) the file.
func opAccess(b *builtinRun, a []any) (any, error) {
	return syscall.Access(b.abs(argStr(a, 0)), uint32(argInt(a, 1))) == nil, nil
}
