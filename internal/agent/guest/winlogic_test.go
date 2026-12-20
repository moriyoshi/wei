package guest

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestWinAbsPath(t *testing.T) {
	for p, want := range map[string]bool{
		`C:\x`: true, `c:/x/y`: true, `D:\`: true, `\\srv\share\x`: true,
		`/x`: false, `\x`: false, `C:x`: false, `C:`: false, ``: false, `x\y`: false,
		`\\?\C:\x`: false, `\\.\pipe\x`: false, `\\\x`: false, `\\a`: false,
	} {
		if got := winAbsPath(p); got != want {
			t.Errorf("winAbsPath(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestWinEntryNameOK(t *testing.T) {
	good := []string{"a", "a/b.txt", "dir/sub dir/f", ".hidden", "a.b.c", "COMX", "con1x", "x/.", "."}
	for _, n := range good {
		if err := winEntryNameOK(n); err != nil {
			t.Errorf("%q refused: %v", n, err)
		}
	}
	bad := []string{
		"a:b", "a/b:stream", "a\\b", "CON", "con.txt", "a/NUL", "nul.tar.gz", "COM1", "lpt9.x", "COM¹",
		"a.", "a/b ", "a<b", `a"b`, "a|b", "a?b", "a*b", "a\x01b", strings.Repeat("x", 256), "CONIN$", "AUX . ",
	}
	for _, n := range bad {
		err := winEntryNameOK(n)
		if err == nil {
			t.Errorf("%q accepted", n)
		} else if !errors.As(err, new(errBadArchive)) {
			t.Errorf("%q: error %T is not a bad-archive error (the API would answer 500)", n, err)
		}
	}
}

func FuzzWinEntryNameOK(f *testing.F) {
	for _, s := range []string{"a/b", "CON", "a:b", "x/../y", "a.", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if winEntryNameOK(name) != nil {
			return
		}
		// What is accepted must not be able to name another place or a device.
		for _, c := range strings.Split(name, "/") {
			if strings.ContainsAny(c, `\:`) || isWinReserved(c) || strings.HasSuffix(c, ".") && c != "." && c != ".." {
				t.Fatalf("accepted %q (component %q)", name, c)
			}
		}
	})
}

func TestEscapeArg(t *testing.T) {
	for in, want := range map[string]string{
		``: `""`, `abc`: `abc`, `a b`: `"a b"`, `a"b`: `"a\"b"`, `a\b`: `a\b`, `a b\`: `"a b\\"`,
		`a\"b`: `"a\\\"b"`, `C:\Program Files\x`: `"C:\Program Files\x"`, "a\tb": "\"a\tb\"",
	} {
		if got := escapeArg(in); got != want {
			t.Errorf("escapeArg(%q) = %s, want %s", in, got, want)
		}
	}
}

// What composeCmdLine writes has to be read back as the same arguments by the
// C runtime's rules (the ones Go implements on Windows).
func FuzzComposeCmdLine(f *testing.F) {
	f.Add(`a b`, `c"d`, `e\`)
	f.Fuzz(func(t *testing.T, a, b, c string) {
		args := []string{a, b, c}
		for _, s := range args {
			if s == "" || strings.ContainsRune(s, 0) {
				return
			}
		}
		got := splitCmdLine(composeCmdLine(args))
		if strings.Join(got, "\x00") != strings.Join(args, "\x00") {
			t.Fatalf("%q -> %q -> %q", args, composeCmdLine(args), got)
		}
	})
}

// splitCmdLine is the C runtime's rule for splitting a command line (without
// the special treatment of the program name).
func splitCmdLine(s string) []string {
	var out []string
	i := 0
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			return out
		}
		var cur []byte
		inQ := false
		for i < len(s) {
			c := s[i]
			if c == '\\' {
				n := 0
				for i < len(s) && s[i] == '\\' {
					n++
					i++
				}
				if i < len(s) && s[i] == '"' {
					cur = append(cur, bytes.Repeat([]byte{'\\'}, n/2)...)
					if n%2 == 1 {
						cur = append(cur, '"')
						i++
					}
				} else {
					cur = append(cur, bytes.Repeat([]byte{'\\'}, n)...)
				}
				continue
			}
			if c == '"' {
				inQ = !inQ
				i++
				continue
			}
			if !inQ && (c == ' ' || c == '\t') {
				break
			}
			cur = append(cur, c)
			i++
		}
		out = append(out, string(cur))
	}
}

func TestWinScriptFiles(t *testing.T) {
	ps := &api.JobSpec{Script: "Write-Host é\nexit 3"}
	files, err := winScriptFiles(ps)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(files["script.ps1"], []byte(utf8BOM)) || !bytes.Contains(files["script.ps1"], []byte("é\r\nexit 3")) {
		t.Errorf("script.ps1 = %q", files["script.ps1"])
	}
	if !bytes.HasPrefix(files["run.ps1"], []byte(utf8BOM)) || !bytes.Contains(files["run.ps1"], []byte("OutputEncoding")) {
		t.Errorf("run.ps1 = %q", files["run.ps1"])
	}
	bat, err := winScriptFiles(&api.JobSpec{Script: "echo hi\r\nexit /b 2\n", Interpreter: api.InterpreterCmd})
	if err != nil {
		t.Fatal(err)
	}
	b := bat["script.bat"]
	if bytes.HasPrefix(b, []byte(utf8BOM)) || !bytes.HasPrefix(b, []byte("@chcp 65001 >nul\r\n")) || bytes.Contains(bytes.ReplaceAll(b, []byte("\r\n"), nil), []byte("\n")) {
		t.Errorf("script.bat = %q", b)
	}
	if _, err := winScriptFiles(&api.JobSpec{Script: "x", Interpreter: "bash"}); err == nil || !strings.Contains(err.Error(), "interpreter") {
		t.Errorf("unknown interpreter: %v", err)
	}
}

func TestWinScriptCmdLine(t *testing.T) {
	got, err := winScriptCmdLine(&api.JobSpec{Args: []string{"a b", `c"d`}}, `C:\Windows\System32`, `C:\Temp\j 1`)
	if err != nil {
		t.Fatal(err)
	}
	want := `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "C:\Temp\j 1\run.ps1" "C:\Temp\j 1\script.ps1" "a b" "c\"d"`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got, err = winScriptCmdLine(&api.JobSpec{Interpreter: api.InterpreterCmd, Args: []string{"x", "y z"}}, `C:\Windows\System32`, `C:\Temp\j`)
	if err != nil {
		t.Fatal(err)
	}
	want = `"C:\Windows\System32\cmd.exe" /d /s /c ""C:\Temp\j\script.bat" x "y z""`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for _, a := range []string{`a"b`, `%PATH%`, "a\nb"} {
		_, err := winScriptCmdLine(&api.JobSpec{Interpreter: api.InterpreterCmd, Args: []string{a}}, `C:\W`, `C:\T`)
		if err == nil || !strings.Contains(err.Error(), "args") {
			t.Errorf("cmd arg %q: error %v should name args", a, err)
		}
	}
}

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"Path=C:\\a", "=C:=C:\\x", "TEMP=C:\\t", "broken"}, map[string]string{"PATH": "C:\\b", "NEW": "1"})
	want := map[string]bool{"PATH=C:\\b": true, "=C:=C:\\x": true, "TEMP=C:\\t": true, "NEW=1": true}
	if len(got) != 4 {
		t.Fatalf("got %q", got)
	}
	for _, kv := range got {
		if !want[kv] {
			t.Errorf("unexpected %q in %q", kv, got)
		}
	}
}

func TestUTF8OrCodePage(t *testing.T) {
	// "é" and "ü" in code page 850 are 0x82 and 0x81: not valid UTF-8.
	cp850 := []byte("caf\x82 gr\x81n\r\n")
	got, _ := io.ReadAll(utf8OrCodePage(bytes.NewReader(cp850), 850))
	if string(got) != "café grün\r\n" {
		t.Errorf("cp850: %q", got)
	}
	// Valid UTF-8 passes unchanged even when a code page is set.
	u := []byte("café 日本語\n")
	got, _ = io.ReadAll(utf8OrCodePage(bytes.NewReader(u), 850))
	if !bytes.Equal(got, u) {
		t.Errorf("utf8 changed: %q", got)
	}
	// Shift-JIS "日本" is 93 FA 96 7B.
	got, _ = io.ReadAll(utf8OrCodePage(bytes.NewReader([]byte("x\x93\xfa\x96\x7b")), 932))
	if string(got) != "x日本" {
		t.Errorf("cp932: %q", got)
	}
	// ASCII first, legacy later: the decision waits.
	got, _ = io.ReadAll(utf8OrCodePage(io.MultiReader(strings.NewReader("hello "), strings.NewReader("caf\x82")), 850))
	if string(got) != "hello café" {
		t.Errorf("late legacy: %q", got)
	}
	// A character split between reads is not mistaken for a code page.
	got, err := io.ReadAll(utf8OrCodePage(iotest.OneByteReader(bytes.NewReader(u)), 850))
	if err != nil || !bytes.Equal(got, u) {
		t.Errorf("split utf8: %q %v", got, err)
	}
	// An unknown code page and UTF-8 itself pass bytes through.
	got, _ = io.ReadAll(utf8OrCodePage(bytes.NewReader(cp850), 65001))
	if !bytes.Equal(got, cp850) {
		t.Errorf("65001 changed bytes")
	}
}
