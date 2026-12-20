package winbuild

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
	"unicode"

	"github.com/moriyoshi/wei/api"
)

func params() AnswerParams {
	return AnswerParams{Language: "en-US", ImageIndex: "2", Password: "Zk3Vd9Qp5Lm2Xr8Tb4Hn7Wc1Ya6", VirtioOS: "2k25",
		WinFspName: "winfsp-2.2.26323.msi", WinFspSHA256: strings.Repeat("ab", 32), WinFsp: []byte("MSI")}
}

func fileMap(t *testing.T, p AnswerParams) map[string]string {
	t.Helper()
	fs, err := Answer(p)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, f := range fs {
		m[f.Name] = string(f.Data)
	}
	return m
}

func TestAnswerFilesAreWellFormedAndComplete(t *testing.T) {
	m := fileMap(t, params())
	for _, n := range []string{"Autounattend.xml", "provision/oobe-unattend.xml"} {
		var v struct{ XMLName xml.Name }
		if err := xml.Unmarshal([]byte(m[n]), &v); err != nil {
			t.Errorf("%s is not well-formed XML: %v", n, err)
		}
		if strings.Contains(m[n], "{{") || strings.Contains(m[n], "@") && strings.Contains(m[n], "@VIRTIOOS@") {
			t.Errorf("%s has an unfilled placeholder", n)
		}
	}
	for _, n := range []string{"provision/build.ps1", "provision/SetupComplete.cmd"} {
		if strings.Contains(m[n], "@VIRTIOOS@") {
			t.Errorf("%s has an unfilled placeholder", n)
		}
		if strings.Contains(strings.ReplaceAll(m[n], "\r\n", ""), "\n") {
			t.Errorf("%s has a bare LF", n)
		}
		for _, c := range m[n] {
			if c > unicode.MaxASCII {
				t.Errorf("%s has a non-ASCII character %q (PowerShell 5 would read it as ANSI)", n, c)
				break
			}
		}
	}
	if !strings.Contains(m["Autounattend.xml"], "<Key>/IMAGE/INDEX</Key>\n              <Value>2</Value>") {
		t.Errorf("the edition is not chosen by index:\n%s", m["Autounattend.xml"])
	}
	if !strings.Contains(m["provision/build.ps1"], `\2k25\amd64`) {
		t.Errorf("the driver folder is not filled in")
	}
	if m["winfsp-2.2.26323.msi"] != "MSI" || !strings.HasPrefix(m["provision/winfsp.sha256"], strings.Repeat("ab", 32)) {
		t.Errorf("WinFsp is not on the disc")
	}
	// the build password is in the answer file, and nowhere else
	for n, c := range m {
		has := strings.Contains(c, params().Password)
		if has != (n == "Autounattend.xml") {
			t.Errorf("%s: contains the build password = %v", n, has)
		}
	}
	if strings.Contains(m["Autounattend.xml"], "ProductKey") {
		t.Errorf("an evaluation answer file has a product key element")
	}
}

func TestAnswerEscapesWhatItIsGiven(t *testing.T) {
	p := params()
	p.ProductKey = `AB<C>&D"E'F-</Key><Evil/>`
	p.Language = "de-DE"
	m := fileMap(t, p)
	u := m["Autounattend.xml"]
	var v struct{ XMLName xml.Name }
	if err := xml.Unmarshal([]byte(u), &v); err != nil {
		t.Fatalf("not well-formed: %v", err)
	}
	if strings.Contains(u, "<Evil/>") || strings.Contains(u, "</Key><Evil") {
		t.Errorf("the product key broke out of its element:\n%s", u)
	}
	if !strings.Contains(u, "AB&lt;C&gt;&amp;D&#34;E&#39;F-&lt;/Key&gt;&lt;Evil/&gt;") {
		t.Errorf("the key is not escaped:\n%s", u)
	}
	// the key is read back as it was
	var doc struct {
		Settings []struct {
			Components []struct {
				UserData struct {
					Key string `xml:"ProductKey>Key"`
				} `xml:"UserData"`
			} `xml:"component"`
		} `xml:"settings"`
	}
	if err := xml.Unmarshal([]byte(u), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range doc.Settings {
		for _, c := range s.Components {
			if c.UserData.Key == p.ProductKey {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("the product key doesn't come back unchanged")
	}
	if !strings.Contains(u, "<UILanguage>de-DE</UILanguage>") || !strings.Contains(m["provision/oobe-unattend.xml"], "<UserLocale>de-DE</UserLocale>") {
		t.Errorf("the language was not used")
	}
	// the key goes in the answer file only
	for n, c := range m {
		if n != "Autounattend.xml" && strings.Contains(c, "Evil") {
			t.Errorf("%s has the key", n)
		}
	}
}

func TestAnswerRefusesWhatIsNotSafe(t *testing.T) {
	cases := map[string]func(*AnswerParams){
		"language":    func(p *AnswerParams) { p.Language = "en-US</UILanguage><x/>" },
		"empty lang":  func(p *AnswerParams) { p.Language = "" },
		"index":       func(p *AnswerParams) { p.ImageIndex = "1</Value>" },
		"driver dir":  func(p *AnswerParams) { p.VirtioOS = `2k25\..` },
		"msi name":    func(p *AnswerParams) { p.WinFspName = "../evil.msi" },
		"msi hash":    func(p *AnswerParams) { p.WinFspSHA256 = "XYZ" },
		"short pass":  func(p *AnswerParams) { p.Password = "short" },
		"msi name 2":  func(p *AnswerParams) { p.WinFspName = "winfsp-1.msi'; calc" },
		"empty index": func(p *AnswerParams) { p.ImageIndex = "" },
	}
	for n, f := range cases {
		p := params()
		f(&p)
		if _, err := Answer(p); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
}

func TestLanguageFromTheISO(t *testing.T) {
	for in, want := range map[string]string{"en-US": "en-US", "de-DE": "de-DE", "zh-Hans-CN": "zh-Hans-CN", "": "en-US", "x'y": "en-US", "en-US<": "en-US", "english": "en-US"} {
		if got := Language(api.WindowsISO{DefaultLanguage: in}); got != want {
			t.Errorf("Language(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVirtioOSDir(t *testing.T) {
	for p, want := range map[string]string{"Windows Server 2025": "2k25", "Windows Server 2022": "2k22"} {
		if got, err := VirtioOSDir(api.WindowsISO{Product: p}); err != nil || got != want {
			t.Errorf("%s: %q %v", p, got, err)
		}
	}
	if _, err := VirtioOSDir(api.WindowsISO{Product: "Windows 11"}); err == nil {
		t.Error("Windows 11 was accepted")
	}
}

func TestPasswords(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p, err := NewPassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 28 || seen[p] || !strings.ContainsFunc(p, unicode.IsUpper) || !strings.ContainsFunc(p, unicode.IsLower) || !strings.ContainsFunc(p, unicode.IsDigit) {
			t.Fatalf("bad password %q", p)
		}
		seen[p] = true
	}
}

func TestCheckScriptTakesSecretsFromStandardInput(t *testing.T) {
	s := string(CheckScript())
	if !strings.Contains(s, "[Console]::In.ReadLine()") || strings.Contains(s, "param(") {
		t.Errorf("the check script should read its secrets from standard input, not take them as arguments")
	}
	if !bytes.Contains(CheckScript(), []byte("\r\n")) {
		t.Errorf("the check script has no CRLF")
	}
}

func TestParseCheck(t *testing.T) {
	leaks, done := ParseCheck("LEAK C:\\Windows\\Panther\\unattend-original.xml\r\nCHECK-DONE 1\r\n")
	if len(leaks) != 1 || done {
		t.Errorf("%v %v", leaks, done)
	}
	if leaks, done = ParseCheck("CHECK-DONE 0\n"); len(leaks) != 0 || !done {
		t.Errorf("%v %v", leaks, done)
	}
	if leaks, done = ParseCheck("CHECK-DONE 3\n"); len(leaks) == 0 || done {
		t.Errorf("a count with no names must still be a leak: %v %v", leaks, done)
	}
	if leaks, done = ParseCheck("nothing\n"); len(leaks) != 0 || done {
		t.Errorf("no ending is not success: %v %v", leaks, done)
	}
	leaks, _ = ParseCheck("LEAK a\x1b[31mb\nCHECK-DONE 1")
	if strings.ContainsRune(leaks[0], 0x1b) {
		t.Errorf("control characters from the guest were kept: %q", leaks[0])
	}
}
