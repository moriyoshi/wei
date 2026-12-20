package api

import (
	"strings"
	"testing"
)

func TestCleanVolumeKeyAccepts(t *testing.T) {
	nfd := "école.txt" // "école.txt" with a combining acute accent
	for _, c := range []struct{ in, want string }{
		{"app.yml", "app.yml"},
		{"_x", "_x"},
		{"-x", "-x"},
		{"レコーディング (2).m4a", "レコーディング (2).m4a"},
		{"日本語のファイル名.txt", "日本語のファイル名.txt"},
		{"全角\u3000スペース.txt", "全角\u3000スペース.txt"},
		{"my file (copy) [1].txt", "my file (copy) [1].txt"},
		{"報告書 #3 & 4, 100% done; 'x' = ~$.md", "報告書 #3 & 4, 100% done; 'x' = ~$.md"},
		{"party \U0001F389.txt", "party \U0001F389.txt"},
		{"heart ❤️.txt", "heart ❤️.txt"},
		{"%2F", "%2F"},
		{"a..b", "a..b"},
		{"Ünïcödé", "Ünïcödé"},
		{nfd, "école.txt"},
		{"ガ.txt", "ガ.txt"},            // カ + combining voiced mark -> ガ
		{"각", "각"},                   // Hangul jamo -> a syllable
		{"CONSOLE.txt", "CONSOLE.txt"}, // not CON
		{"com10", "com10"},             // not COM1..COM9
		{"x.con", "x.con"},             // the device is the part before the first dot
		{strings.Repeat("a", 255), strings.Repeat("a", 255)},
		{strings.Repeat("あ", 85), strings.Repeat("あ", 85)}, // 255 bytes
	} {
		got, why := CleanVolumeKey(c.in)
		if why != "" || got != c.want {
			t.Errorf("CleanVolumeKey(%q) = %q, %q; want %q", c.in, got, why, c.want)
		}
		if !ValidVolumeKey(c.in) {
			t.Errorf("ValidVolumeKey(%q) = false", c.in)
		}
	}
}

func TestCleanVolumeKeyRefuses(t *testing.T) {
	for _, c := range []struct{ name, in, part string }{
		{"empty", "", "empty"},
		{"slash", "a/b", `"/"`},
		{"encoded slash is just text but a slash is not", "../x", `"/"`},
		{"backslash", `a\b`, `"\\"`},
		{"NUL", "a\x00b", "NUL"},
		{"control", "a\x07b", "control character U+0007"},
		{"newline", "a\nb", "control character U+000A"},
		{"DEL", "a\x7fb", "control character U+007F"},
		{"C1 control", "a\u0085b", "control character U+0085"},
		{"bidi override", "evil\u202Etxt.exe", "format character U+202E"},
		{"zero width space", "a\u200Bb", "format character U+200B"},
		{"zero width joiner", "\U0001F468\u200D\U0001F469", "format character U+200D"},
		{"byte order mark", "\uFEFFa", "format character U+FEFF"},
		{"private use", "a", "private-use character U+E000"},
		{"unassigned", "a͸", "unassigned code point U+0378"},
		{"noncharacter", "a￿", "unassigned code point U+FFFF"},
		{"replacement character", "a�b", "U+FFFD"},
		{"line separator", "a\u2028b", "line or paragraph separator U+2028"},
		{"invalid UTF-8", "a\xffb", "not valid UTF-8"},
		{"less than", "a<b", `"<"`},
		{"greater than", "a>b", `">"`},
		{"colon", "a:b", `":"`},
		{"quote", `a"b`, `"\""`},
		{"pipe", "a|b", `"|"`},
		{"question mark", "a?b", `"?"`},
		{"asterisk", "a*b", `"*"`},
		{"leading dot", ".hidden", "starts with a dot"},
		{"dot data", "..data", "starts with a dot"},
		{"single dot", ".", "starts with a dot"},
		{"leading space", " a", "starts with a space"},
		{"trailing space", "a ", "ends with a space"},
		{"trailing ideographic space", "a\u3000", "ends with a space"},
		{"trailing no-break space", "a\u00A0", "ends with a space"},
		{"trailing dot", "a.", "ends with a dot"},
		{"CON", "CON", "device CON"},
		{"con with an extension", "con.txt", "device CON"},
		{"Prn upper and lower", "Prn.tar.gz", "device PRN"},
		{"AUX", "aux", "device AUX"},
		{"NUL", "NUL.x", "device NUL"},
		{"COM1", "COM1", "device COM1"},
		{"com9 with an extension", "com9.log", "device COM9"},
		{"LPT5", "lpt5", "device LPT5"},
		{"superscript COM", "COM¹.txt", "device COM"},
		{"device with a space before the dot", "con .txt", "device CON"},
		{"CONIN$", "CONIN$", "device CONIN$"},
		{"256 bytes", strings.Repeat("a", 256), "256 bytes"},
		{"86 Japanese letters", strings.Repeat("あ", 86), "258 bytes"},
		{"huge", strings.Repeat("a", 100000), "bytes"},
	} {
		got, why := CleanVolumeKey(c.in)
		if why == "" {
			t.Errorf("%s: CleanVolumeKey(%q) = %q, accepted", c.name, c.in, got)
			continue
		}
		if !strings.Contains(why, c.part) {
			t.Errorf("%s: reason %q does not say %q", c.name, why, c.part)
		}
		if ValidVolumeKey(c.in) {
			t.Errorf("%s: ValidVolumeKey(%q) = true", c.name, c.in)
		}
	}
}

func TestFoldVolumeKeyCollisions(t *testing.T) {
	same := [][2]string{
		{"App.yml", "app.yml"},
		{"README", "readme"},
		{"Ünï.txt", "ünï.txt"},
		{"ÅNGSTRÖM", "ångström"},
		{"K", "k"},     // Kelvin sign folds to k
		{"ΣΑΣ", "σας"}, // Greek sigma and final sigma
		{"ＡＢＣ", "ａｂｃ"},
	}
	for _, p := range same {
		if FoldVolumeKey(p[0]) != FoldVolumeKey(p[1]) {
			t.Errorf("%q and %q should fold the same", p[0], p[1])
		}
	}
	for _, p := range [][2]string{{"a", "b"}, {"ß", "ss"}, {"レコ", "れこ"}} {
		if FoldVolumeKey(p[0]) == FoldVolumeKey(p[1]) {
			t.Errorf("%q and %q should stay apart", p[0], p[1])
		}
	}
}

func TestVolumeFilesRequestCollidesAndRefuses(t *testing.T) {
	for body, want := range map[string]string{
		`{"name":"c","kind":"config","files":[{"key":"A.yml","content":"x"},{"key":"a.yml","content":"y"}]}`:  "/files/1/key",
		`{"name":"c","kind":"config","files":[{"key":"é.txt","content":"x"},{"key":"é.txt","content":"y"}]}`: "/files/1/key",
		`{"name":"c","kind":"config","files":[{"key":"レコーディング/x","content":"x"}]}`:                            "/files/0/key",
		`{"name":"c","kind":"config","files":[{"key":"evil\u202Etxt","content":"x"}]}`:                        "/files/0/key",
		`{"name":"c","kind":"config","files":[{"key":"CON.txt","content":"x"}]}`:                              "/files/0/key",
	} {
		var req VolumeRequest
		errs := DecodeRequest([]byte(body), &req)
		if len(errs) == 0 || errs[0].Pointer != want {
			t.Errorf("%s: errors %v, want one at %s", body, errs, want)
		}
	}
	// What a Mac sends (NFD) and a Japanese name are taken; the daemon stores the NFC form.
	var ok VolumeRequest
	if errs := DecodeRequest([]byte(`{"name":"c","kind":"config","files":[{"key":"レコーディング (2).m4a","content_base64":"AAEC"},{"key":"école","content":"x"}]}`), &ok); len(errs) > 0 {
		t.Fatalf("refused: %v", errs)
	}
	// A removal and a new name that differs in case is a rename in one PATCH.
	var patch VolumePatch
	if errs := DecodeRequest([]byte(`{"files":[{"key":"Old.txt","remove":true},{"key":"old.txt","content":"x"}]}`), &patch); len(errs) > 0 {
		t.Fatalf("rename refused: %v", errs)
	}
	var twice VolumePatch
	if errs := DecodeRequest([]byte(`{"files":[{"key":"a","content":"x"},{"key":"a","content":"y"}]}`), &twice); len(errs) == 0 {
		t.Fatal("the same key twice was taken")
	}
}

func TestSecretLikeVolumeKeyUnicode(t *testing.T) {
	for k, secret := range map[string]bool{
		"パスワード.txt":       true,
		"DBのパスワード":        true,
		"ｐａｓｓｗｏｒｄ.txt":    true, // full-width letters
		"ﾊﾟｽﾜｰﾄﾞ.txt":     true, // half-width katakana
		"トークン":            true,
		"秘密鍵.pem":         true,
		"証明書.pem":         false,
		"設定ファイル.yml":      false,
		"レコーディング (2).m4a": false,
		"Ünï-Token.txt":   true,
	} {
		if got := SecretLikeVolumeKey(k) != ""; got != secret {
			t.Errorf("SecretLikeVolumeKey(%q) = %v, want %v", k, got, secret)
		}
	}
}
