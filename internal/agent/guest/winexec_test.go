package guest

import "testing"

func TestWinLookPath(t *testing.T) {
	files := map[string]bool{
		`C:\Windows\System32\cmd.exe`: true, `C:\Windows\System32\where.exe`: true,
		`C:\tools\run.bat`: true, `C:\tools\both.exe`: true, `C:\tools\both.bat`: true,
		`D:\x\prog.exe`: true, `C:\Program Files\app\a.cmd`: true,
	}
	exists := func(p string) bool { return files[p] }
	const path = `C:\Windows\System32;"C:\tools";;C:\Program Files\app\`
	const ext = ".COM;.EXE;.BAT;.CMD"
	for _, c := range []struct{ name, want string }{
		{"cmd", `C:\Windows\System32\cmd.exe`},
		{"where.exe", `C:\Windows\System32\where.exe`},
		{"run", `C:\tools\run.bat`},
		{"both", `C:\tools\both.exe`}, // the order of PATHEXT decides
		{"a", `C:\Program Files\app\a.cmd`},
		{`D:\x\prog`, `D:\x\prog.exe`},
		{`D:\x\prog.exe`, `D:\x\prog.exe`},
		{"nothere", ""},
		{`E:\x\prog`, ""},
	} {
		got, err := winLookPath(c.name, path, ext, exists)
		if (err != nil) != (c.want == "") || got != c.want {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	// With no PATHEXT the usual ones are tried.
	if got, err := winLookPath("run", path, "", exists); err != nil || got != `C:\tools\run.bat` {
		t.Errorf("%q %v", got, err)
	}
}

// A bare name is looked up on the job's PATH only: a file of that name in the
// folder the agent happens to run in is not used.
func TestWinLookPathIgnoresTheCurrentFolder(t *testing.T) {
	exists := func(p string) bool { return p == `cmd.exe` || p == `.\cmd.exe` }
	if got, err := winLookPath("cmd", `C:\nope`, ".EXE", exists); err == nil {
		t.Errorf("found %q", got)
	}
}

func TestEnvValueAndSort(t *testing.T) {
	env := []string{"Path=C:\\a", "ComSpec=x", "=C:=C:\\", "temp=T", "ALLUSERSPROFILE=p"}
	if envValue(env, "PATH") != `C:\a` || envValue(env, "TEMP") != "T" || envValue(env, "missing") != "" {
		t.Error("lookup is case-insensitive")
	}
	got := sortEnv(env)
	want := []string{"=C:=C:\\", "ALLUSERSPROFILE=p", "ComSpec=x", "Path=C:\\a", "temp=T"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%q, want %q", got, want)
		}
	}
	if env[0] != "Path=C:\\a" {
		t.Error("the input was changed")
	}
}
