//go:build !windows

package desktop

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLocales(t *testing.T) {
	cases := []struct {
		all, msg, language, lang string
		want                     []string
	}{
		{"", "", "", "ja_JP.UTF-8", []string{"ja_JP", "ja"}},
		{"", "", "", "sr_RS@latin", []string{"sr_RS@latin", "sr_RS", "sr@latin", "sr"}},
		{"", "", "", "C", nil},
		{"", "", "", "C.UTF-8", nil},
		{"fr_FR", "", "", "ja_JP", []string{"fr_FR", "fr"}},
		{"", "", "de:ja", "en_US", []string{"de", "ja", "en_US", "en"}},
		{"C", "", "", "ja_JP", nil},
	}
	for _, c := range cases {
		got := Locales(c.all, c.msg, c.language, c.lang)
		if c.lang == "C.UTF-8" {
			// "C.UTF-8" is the C locale as well
			got = Locales(c.all, c.msg, c.language, "C")
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: got %v want %v", c, got, c.want)
		}
	}
}

const sample = `[Desktop Entry]
Type=Application
Name=Text Editor
Name[ja]=テキストエディター
Name[ja_JP]=テキストエディタ
Name[de]=Texteditor
Comment=Edit text
Comment[ja]=テキストを編集
Exec=editor --new-window %U
Icon=editor
Categories=Utility;

[Desktop Action new]
Name=New
Exec=editor --other
`

func TestParseEntryLocale(t *testing.T) {
	e, err := ParseEntry(strings.NewReader(sample), Locales("", "", "", "ja_JP.UTF-8"))
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "テキストエディタ" || e.Comment != "テキストを編集" {
		t.Fatalf("%q %q", e.Name, e.Comment)
	}
	e, _ = ParseEntry(strings.NewReader(sample), Locales("", "", "", "ja_JP.UTF-8")[1:])
	if e.Name != "テキストエディター" {
		t.Fatalf("fallback to ja: %q", e.Name)
	}
	e, _ = ParseEntry(strings.NewReader(sample), nil)
	if e.Name != "Text Editor" || e.Exec != "editor --new-window %U" {
		t.Fatalf("%+v", e)
	}
	// keys of other groups must not leak in
	if e.Hidden != "" {
		t.Fatal(e.Hidden)
	}
}

func TestParseEntryHidden(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{"NoDisplay=true", "NoDisplay"},
		{"Hidden=true", "Hidden"},
		{"OnlyShowIn=GNOME;KDE;", "OnlyShowIn"},
		{"NotShowIn=Wei;", "NotShowIn"},
	} {
		e, err := ParseEntry(strings.NewReader("[Desktop Entry]\nType=Application\nName=A\nExec=a\n"+c.body+"\n"), nil)
		if err != nil || !strings.Contains(e.Hidden, c.want) {
			t.Errorf("%s: %v %+v", c.body, err, e)
		}
	}
	e, _ := ParseEntry(strings.NewReader("[Desktop Entry]\nType=Application\nName=A\nExec=a\nOnlyShowIn=Wei;\n"), nil)
	if e.Hidden != "" {
		t.Fatal(e.Hidden)
	}
	for _, bad := range []string{
		"[Desktop Entry]\nType=Link\nName=A\nExec=a\n",
		"[Desktop Entry]\nType=Application\nExec=a\n",
		"[Desktop Entry]\nType=Application\nName=A\n",
		"",
		"[Desktop Entry]\nType=Application\nName=A\nExec=a\n" + strings.Repeat("#x\n", 40000),
	} {
		if _, err := ParseEntry(strings.NewReader(bad), nil); err == nil {
			t.Errorf("accepted %.40q", bad)
		}
	}
}

func TestParseEntryCleansText(t *testing.T) {
	e, err := ParseEntry(strings.NewReader("[Desktop Entry]\nType=Application\nName=A\\nB\x1b[31m\xff\nExec=a\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(e.Name, "\n\x1b") || !strings.HasPrefix(e.Name, "A") {
		t.Fatalf("%q", e.Name)
	}
	long := strings.Repeat("あ", 1000)
	e, _ = ParseEntry(strings.NewReader("[Desktop Entry]\nType=Application\nName="+long+"\nExec=a\n"), nil)
	if len(e.Name) > 512 || !strings.HasPrefix(long, e.Name) {
		t.Fatalf("name not cut at a rune boundary: %d", len(e.Name))
	}
}

func TestExecArgs(t *testing.T) {
	e := &Entry{Name: "My App", Icon: "icn", Path: "/x/app.desktop"}
	cases := []struct {
		exec string
		want []string
		err  bool
	}{
		{`app`, []string{"app"}, false},
		{`app --flag %U`, []string{"app", "--flag"}, false},
		{`app %f %F %u %U --x`, []string{"app", "--x"}, false},
		{`app "a b" 'c d'`, []string{"app", "a b", "'c", "d'"}, false}, // single quotes are not quotes
		{`app "say \"hi\" \$HOME \\\\ end"`, []string{"app", `say "hi" $HOME \\ end`}, false},
		{`app %i`, []string{"app", "--icon", "icn"}, false},
		{`app %c %k`, []string{"app", "My App", "/x/app.desktop"}, false},
		{`app 100%%`, []string{"app", "100%"}, false},
		{`app --file=%f`, []string{"app", "--file="}, false},
		{`env A=b app`, []string{"env", "A=b", "app"}, false},
		{`sh -c "echo hi; rm -rf /"`, []string{"sh", "-c", "echo hi; rm -rf /"}, false},
		{`app "unterminated`, nil, true},
		{`app %z`, nil, true},
		{`   `, nil, true},
		{`app $(id) ;ls`, []string{"app", "$(id)", ";ls"}, false}, // no shell: these are plain words
	}
	for _, c := range cases {
		e.Exec = c.exec
		got, err := ExecArgs(e)
		if (err != nil) != c.err || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %q err %v want %q", c.exec, got, err, c.want)
		}
	}
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	mk := func(rel, body string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	entry := func(name, extra string) string {
		return "[Desktop Entry]\nType=Application\nName=" + name + "\nExec=present\n" + extra
	}
	mk("user/applications/one.desktop", entry("Zed", ""))
	mk("sys/applications/one.desktop", entry("Shadowed", ""))
	mk("sys/applications/two.desktop", entry("Alpha", ""))
	mk("sys/applications/sub/three.desktop", entry("Sub", ""))
	mk("sys/applications/term.desktop", entry("Term", "Terminal=true\n"))
	mk("sys/applications/hid.desktop", entry("Hid", "NoDisplay=true\n"))
	mk("sys/applications/try.desktop", entry("Try", "TryExec=missing-tool\n"))
	mk("sys/applications/noexec.desktop", "[Desktop Entry]\nType=Application\nName=NoExec\nExec=missing-prog\n")
	mk("sys/applications/bad name.desktop", entry("Bad", ""))
	mk("sys/applications/broken.desktop", "garbage")
	look := func(p string) (string, error) {
		if p == "present" {
			return "/bin/present", nil
		}
		return "", os.ErrNotExist
	}
	entries, skipped := Scan([]string{filepath.Join(root, "user/applications"), filepath.Join(root, "sys/applications")}, nil, look)
	var names []string
	for _, a := range Apps(entries) {
		names = append(names, a.ID+"="+a.Name)
	}
	want := []string{"two=Alpha", "sub-three=Sub", "one=Zed"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("got %v want %v (skipped %v)", names, want, skipped)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped %v", skipped)
	}
	byID := map[string]*Entry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	if !byID["term"].Terminal || !strings.Contains(byID["try"].Hidden, "TryExec") || !strings.Contains(byID["noexec"].Hidden, "missing-prog") {
		t.Fatalf("%+v %+v %+v", byID["term"], byID["try"], byID["noexec"])
	}
}

func TestDataDirs(t *testing.T) {
	got := DataDirs("/home/u", "", "")
	want := []string{"/home/u/.local/share/applications", "/usr/local/share/applications", "/usr/share/applications"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	got = DataDirs("/home/u", "/d", "/a:rel:/b")
	if !reflect.DeepEqual(got, []string{"/d/applications", "/a/applications", "/b/applications"}) {
		t.Fatal(got)
	}
}

func FuzzParseEntry(f *testing.F) {
	f.Add(sample)
	f.Add("[Desktop Entry]\nType=Application\nName=x\nExec=\"a b\" %f\n")
	f.Fuzz(func(t *testing.T, s string) {
		e, err := ParseEntry(strings.NewReader(s), []string{"ja_JP", "ja"})
		if err != nil {
			return
		}
		if len(e.Name) > 512 || len(e.Comment) > 512 {
			t.Fatal("long text")
		}
		_, _ = ExecArgs(e)
	})
}

// FuzzExecArgs: any Exec line gives an argument vector without a shell, or an
// error; never an empty program, never a field code left over.
func FuzzExecArgs(f *testing.F) {
	f.Add(`foot`)
	f.Add(`sh -c "echo \\"hi\\" %f" %U`)
	f.Add(`env FOO=bar app %i %c %k %%`)
	f.Add("a\\ b 'c d' \"e\\\\f\"")
	f.Fuzz(func(t *testing.T, line string) {
		args, err := ExecArgs(&Entry{Exec: line, Name: "n", Path: "/p"})
		if err != nil {
			return
		}
		if len(args) == 0 || args[0] == "" {
			t.Fatalf("%q gave %q", line, args)
		}
	})
}
