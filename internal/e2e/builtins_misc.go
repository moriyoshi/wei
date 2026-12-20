package e2e

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

func metaBuiltins() []builtinDef {
	static := func(name, usage, doc string) builtinDef {
		return builtinDef{Name: name, Usage: usage, Doc: doc, Static: true,
			Fn: func(*Session, *starlark.Thread, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
				return starlark.None, nil
			}}
	}
	return []builtinDef{
		static("describe", `describe("one sentence")`, "Says what the scenario shows. Required, once, at the top level, with a string literal: the runner reads it before running anything."),
		static("targets", `targets("podman", "host")`, "Names the targets the scenario is meant for. Required. A scenario that is not meant for the target in use is left out of the run (it is listed, but it is neither a pass nor a skip). A scenario that passes on `fake` says nothing about Incus, so name `fake` only for contract checks that hold on both engines."),
		static("requires", `requires("incus", "unprivileged")`, "Names the capabilities the scenario needs. Where the target lacks one, the scenario is skipped with the reason, and only then."),
		{Name: "skip", Usage: "skip(reason)", Doc: "Ends the scenario as SKIPPED, with the reason. For conditions only the scenario can test; a missing capability is better declared with requires().",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var reason string
				if err := starlark.UnpackArgs("skip", args, kwargs, "reason", &reason); err != nil {
					return nil, err
				}
				if strings.TrimSpace(reason) == "" {
					return nil, errors.New("skip needs a reason")
				}
				return nil, &skipSignal{Reason: reason}
			}},
	}
}

func miscBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "log", Usage: "log(*values)", Doc: "Writes to the scenario's log.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				parts := make([]string, len(args))
				for i, a := range args {
					if str, ok := starlark.AsString(a); ok {
						parts[i] = str
					} else {
						parts[i] = a.String()
					}
				}
				s.logf("%s", strings.Join(parts, " "))
				return starlark.None, nil
			}},
		{Name: "sleep", Usage: "sleep(seconds)", Doc: "Waits. Prefer retry() or wait_state() to a fixed sleep.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sec number
				if err := starlark.UnpackArgs("sleep", args, kwargs, "seconds", &sec); err != nil {
					return nil, err
				}
				return starlark.None, sleepCtx(s.ctx, time.Duration(float64(sec)*float64(time.Second)))
			}},
		{Name: "now", Usage: "now()", Doc: "Seconds since the Unix epoch, as a float.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return starlark.Float(float64(time.Now().UnixNano()) / 1e9), nil
			}},
		{Name: "windows_image", Usage: "windows_image()", Needs: CapWindowsImage,
			Doc: "The alias (or fingerprint) of the Windows image that is already in the target's Incus, named by the environment variable " + WindowsImageEnv + ": an image with image.os=windows, requirements.cdrom_agent=true and requirements.secureboot=false. A scenario that uses it says `requires(\"windows-image\")` (and `vm`). Adding the image as a box by this name is how a scenario names it.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("windows_image", args, kwargs); err != nil {
					return nil, err
				}
				name := strings.TrimSpace(os.Getenv(WindowsImageEnv))
				if name == "" {
					return nil, errors.New("no Windows image is named (set " + WindowsImageEnv + ")")
				}
				return starlark.String(name), nil
			}},
		{Name: "windows_iso_path", Usage: "windows_iso_path()", Needs: CapWindowsISO,
			Doc: "The path of the Windows installation ISO that the environment variable " + WindowsISOEnv + " names, a file of the machine that runs the scenario. A scenario that uses it says `requires(\"incus\", \"vm\", \"windows-iso\")`. The capability is off unless the variable is set.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("windows_iso_path", args, kwargs); err != nil {
					return nil, err
				}
				p := strings.TrimSpace(os.Getenv(WindowsISOEnv))
				if p == "" {
					return nil, errors.New("no Windows ISO is named (set " + WindowsISOEnv + ")")
				}
				return starlark.String(p), nil
			}},
		{Name: "windows_memory_mib", Usage: "windows_memory_mib()", Needs: CapWindowsImage,
			Doc: "The memory, in MiB, to give a Windows virtual machine: the integer in the environment variable " + WindowsMemoryEnv + " when it is set, else 2048 (2816 or more crashes the firmware on AMD under WSL). A value that is not an integer, or is below 1024, is refused.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("windows_memory_mib", args, kwargs); err != nil {
					return nil, err
				}
				raw := strings.TrimSpace(os.Getenv(WindowsMemoryEnv))
				if raw == "" {
					return starlark.MakeInt(2048), nil
				}
				n, err := strconv.Atoi(raw)
				if err != nil {
					return nil, fmt.Errorf("%s is %q: it must be a whole number of MiB", WindowsMemoryEnv, raw)
				}
				if n < 1024 {
					return nil, fmt.Errorf("%s is %d: a Windows machine needs at least 1024 MiB", WindowsMemoryEnv, n)
				}
				return starlark.MakeInt(n), nil
			}},
		{Name: "getenv", Usage: `getenv(name, default="")`, Doc: "An environment variable of the runner.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var name, def string
				if err := starlark.UnpackArgs("getenv", args, kwargs, "name", &name, "default?", &def); err != nil {
					return nil, err
				}
				if v, ok := os.LookupEnv(name); ok {
					return starlark.String(v), nil
				}
				return starlark.String(def), nil
			}},
		{Name: "fail", Usage: "fail(message)", Doc: "Fails the scenario.", CanFail: true,
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var msg string
				if err := starlark.UnpackArgs("fail", args, kwargs, "message", &msg); err != nil {
					return nil, err
				}
				return nil, errors.New(msg)
			}},
		{Name: "assert_eq", Usage: "assert_eq(got, want, message=\"\")", Doc: "Fails unless the two values are equal; the failure shows both.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var got, want starlark.Value
				var msg string
				if err := starlark.UnpackArgs("assert_eq", args, kwargs, "got", &got, "want", &want, "message?", &msg); err != nil {
					return nil, err
				}
				eq, err := starlark.Equal(got, want)
				if err != nil {
					return nil, err
				}
				if !eq {
					return nil, fmt.Errorf("%sgot %s, want %s", prefixMsg(msg), got.String(), want.String())
				}
				return starlark.None, nil
			}},
		{Name: "assert_ne", Usage: "assert_ne(got, unwanted, message=\"\")", Doc: "Fails if the two values are equal.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var got, un starlark.Value
				var msg string
				if err := starlark.UnpackArgs("assert_ne", args, kwargs, "got", &got, "unwanted", &un, "message?", &msg); err != nil {
					return nil, err
				}
				eq, err := starlark.Equal(got, un)
				if err != nil {
					return nil, err
				}
				if eq {
					return nil, fmt.Errorf("%sgot %s, which was not wanted", prefixMsg(msg), got.String())
				}
				return starlark.None, nil
			}},
		{Name: "assert_true", Usage: "assert_true(condition, message=\"\")", Doc: "Fails unless the condition is true.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var cond starlark.Value
				var msg string
				if err := starlark.UnpackArgs("assert_true", args, kwargs, "condition", &cond, "message?", &msg); err != nil {
					return nil, err
				}
				if !bool(cond.Truth()) {
					if msg == "" {
						msg = "the condition is false"
					}
					return nil, errors.New(msg)
				}
				return starlark.None, nil
			}},
		{Name: "assert_contains", Usage: "assert_contains(haystack, needle, message=\"\")", Doc: "Fails unless the string, list or dict contains the value; for a string the failure shows the start and end of it.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return assertContains(args, kwargs, true)
			}},
		{Name: "assert_not_contains", Usage: "assert_not_contains(haystack, needle, message=\"\")", Doc: "The opposite of assert_contains.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return assertContains(args, kwargs, false)
			}},
		{Name: "assert_matches", Usage: "assert_matches(text, regexp, message=\"\")", Doc: "Fails unless the regular expression (Go syntax) matches somewhere in the text.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var text, re, msg string
				if err := starlark.UnpackArgs("assert_matches", args, kwargs, "text", &text, "regexp", &re, "message?", &msg); err != nil {
					return nil, err
				}
				rx, err := regexp.Compile(re)
				if err != nil {
					return nil, err
				}
				if !rx.MatchString(text) {
					return nil, fmt.Errorf("%s%q does not match /%s/", prefixMsg(msg), clipMiddle(text, 400), re)
				}
				return starlark.None, nil
			}},
		{Name: "retry", Usage: "retry(fn, timeout=30, every=1)", Doc: "Calls fn() until it returns without failing, and returns its value. Use it for things that become true eventually. The failure of the last call is reported when the time runs out. Only failures of fn() itself are retried.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var fn starlark.Callable
				timeout, every := number(30), number(1)
				if err := starlark.UnpackArgs("retry", args, kwargs, "fn", &fn, "timeout?", &timeout, "every?", &every); err != nil {
					return nil, err
				}
				deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
				for {
					v, err := starlark.Call(th, fn, nil, nil)
					if err == nil {
						return v, nil
					}
					var sk *skipSignal
					if errors.As(err, &sk) || s.ctx.Err() != nil {
						return nil, err
					}
					if time.Now().After(deadline) {
						return nil, fmt.Errorf("still failing after %v: %w", time.Duration(float64(timeout)*float64(time.Second)), err)
					}
					if err := sleepCtx(s.ctx, time.Duration(float64(every)*float64(time.Second))); err != nil {
						return nil, err
					}
				}
			}},
		{Name: "attempt", Usage: "attempt(fn)", Doc: "Calls fn() once and returns {ok, error, value}: a failure of fn (an assert, a request that fails, a fail()) is returned as `error` text instead of ending the scenario. It is for a scenario that checks many independent things and reports them all (a table), then fails once with the table. A skip() inside still skips the scenario, and a scenario that is being stopped is stopped. What fn did before it failed stays done: the environments and the like are still removed at the end.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var fn starlark.Callable
				if err := starlark.UnpackArgs("attempt", args, kwargs, "fn", &fn); err != nil {
					return nil, err
				}
				v, err := starlark.Call(th, fn, nil, nil)
				if err == nil {
					d := dictOf("ok", true, "error", "")
					_ = d.SetKey(starlark.String("value"), v)
					return d, nil
				}
				var sk *skipSignal
				if errors.As(err, &sk) || s.ctx.Err() != nil {
					return nil, err
				}
				return dictOf("ok", false, "error", err.Error(), "value", starlark.None), nil
			}},
		{Name: "on_cleanup", Usage: "on_cleanup(script_or_function, early=False)", Doc: "Registers something to run when the scenario ends, passed or failed, last registered first: a shell script (run on the target host) or a function. Use it for whatever the scenario creates outside the daemon (an Incus instance, a trust entry); environments, boxes and temp_dir()s are removed by the harness without it. Normally it runs after the environments are removed. early=True runs it before, for something the scenario broke on purpose and the daemon needs mended to clean up (a mount over a machine's storage).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var v starlark.Value
				early := false
				if err := starlark.UnpackArgs("on_cleanup", args, kwargs, "script_or_function", &v, "early?", &early); err != nil {
					return nil, err
				}
				switch x := v.(type) {
				case starlark.String:
					s.addCleanup(cleanup{what: string(x), script: string(x), early: early})
				case starlark.Callable:
					s.addCleanup(cleanup{what: x.Name(), fn: x, early: early})
				default:
					return nil, fmt.Errorf("on_cleanup takes a script or a function, not %s", v.Type())
				}
				return starlark.None, nil
			}},
		{Name: "temp_dir", Usage: `temp_dir(label="", owner=None)`, Doc: "Makes a directory that is removed when the scenario ends, and returns its path. It is the only place write_file and remove_all may touch. As root the directory is under /var/tmp/wei-e2e and owned by 1000:1000 (the owner of synced folders); owner=\"UID:GID\" says otherwise.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var label, owner string
				if err := starlark.UnpackArgs("temp_dir", args, kwargs, "label?", &label, "owner?", &owner); err != nil {
					return nil, err
				}
				if label == "" {
					label = "x"
				}
				label = unsafeName.ReplaceAllString(strings.ToLower(label), "-")
				dir, err := s.tmp.mkdir(tempBase(), label)
				if err != nil {
					return nil, err
				}
				if owner == "" && os.Geteuid() == 0 {
					owner = "1000:1000"
				}
				if owner != "" {
					var uid, gid int
					if _, err := fmt.Sscanf(owner, "%d:%d", &uid, &gid); err != nil {
						return nil, fmt.Errorf("owner %q is not UID:GID", owner)
					}
					if err := os.Chown(dir, uid, gid); err != nil {
						return nil, err
					}
				}
				return starlark.String(dir), nil
			}},
		{Name: "write_file", Usage: "write_file(path, content, mode=0o644)", Doc: "Writes a file under a temp_dir() of this scenario, making the folders. Nowhere else. When the runner is root, the file and the folders it made get the owner of the temp_dir (a synced folder is only usable by its owner).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var path, content string
				mode := 0o644
				if err := starlark.UnpackArgs("write_file", args, kwargs, "path", &path, "content", &content, "mode?", &mode); err != nil {
					return nil, err
				}
				target, err := resolveRemovable(s.tmp.list(), path)
				if err != nil {
					return nil, fmt.Errorf("write_file: %w", err)
				}
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(target, []byte(content), os.FileMode(mode)); err != nil {
					return nil, err
				}
				return starlark.None, s.chownToRoot(target)
			}},
		{Name: "read_file", Usage: "read_file(path)", Doc: "Reads a file of the runner's machine.", CanFail: true,
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var path string
				if err := starlark.UnpackArgs("read_file", args, kwargs, "path", &path); err != nil {
					return nil, err
				}
				b, err := os.ReadFile(path)
				return starlark.String(b), err
			}},
		{Name: "remove_all", Usage: "remove_all(path)", Doc: "Deletes a file or folder inside a temp_dir() of this scenario. Anything outside is refused: the sandbox, not the argument check, is what makes this safe.", CanFail: true,
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var path string
				if err := starlark.UnpackArgs("remove_all", args, kwargs, "path", &path); err != nil {
					return nil, err
				}
				return starlark.None, s.tmp.remove(path)
			}},
		{Name: "free_port", Usage: "free_port()", Doc: "A TCP port nothing listens on, which the scenario may forward. The harness checks at the end that it is not left listening.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					return nil, err
				}
				p := l.Addr().(*net.TCPAddr).Port
				l.Close()
				s.claimPort(p)
				return starlark.MakeInt(p), nil
			}},
		{Name: "claim_port", Usage: "claim_port(port)", Doc: "Tells the harness the scenario will make something listen on the port, so that the leak check looks at it. Specs given to env_put are scanned for forwarded ports automatically.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var p int
				if err := starlark.UnpackArgs("claim_port", args, kwargs, "port", &p); err != nil {
					return nil, err
				}
				s.claimPort(p)
				return starlark.None, nil
			}},
	}
}

func prefixMsg(m string) string {
	if m == "" {
		return ""
	}
	return m + ": "
}

func tempBase() string {
	if v := os.Getenv("WEI_E2E_TMP"); v != "" {
		return v
	}
	if os.Geteuid() == 0 {
		return "/var/tmp/wei-e2e"
	}
	return os.TempDir()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func clipMiddle(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n/2] + "\n...(" + strconv.Itoa(len(s)-n) + " bytes left out)...\n" + s[len(s)-n/2:]
}

func assertContains(args starlark.Tuple, kwargs []starlark.Tuple, want bool) (starlark.Value, error) {
	var hay, needle starlark.Value
	var msg string
	name := "assert_contains"
	if !want {
		name = "assert_not_contains"
	}
	if err := starlark.UnpackArgs(name, args, kwargs, "haystack", &hay, "needle", &needle, "message?", &msg); err != nil {
		return nil, err
	}
	var has bool
	if h, ok := hay.(starlark.String); ok {
		n, ok := starlark.AsString(needle)
		if !ok {
			return nil, fmt.Errorf("%s: a string can only contain a string, not %s", name, needle.Type())
		}
		has = strings.Contains(string(h), n)
	} else {
		v, err := starlark.Binary(syntax.IN, needle, hay)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		has = bool(v.Truth())
	}
	if has == want {
		return starlark.None, nil
	}
	shown := hay.String()
	if str, ok := hay.(starlark.String); ok {
		shown = clipMiddle(string(str), 1500)
	}
	if want {
		return nil, fmt.Errorf("%snot found: %s\nin: %s", prefixMsg(msg), needle.String(), shown)
	}
	return nil, fmt.Errorf("%sfound, but should not be there: %s\nin: %s", prefixMsg(msg), needle.String(), shown)
}

func ctxTimeout(parent context.Context, d time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(parent, d)
	return ctx, cancel
}

// chownToRoot gives path, and the folders between it and the temp_dir that
// holds it, the owner of that temp_dir. Only root can change owners; for
// anyone else nothing differs from the temp_dir's own owner anyway.
func (s *Session) chownToRoot(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	for _, root := range s.tmp.list() {
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		fi, err := os.Stat(root)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		for p := path; p != root && len(p) > len(root); p = filepath.Dir(p) {
			if err := os.Lchown(p, int(st.Uid), int(st.Gid)); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}
