package kblayouts

import "testing"

func TestTable(t *testing.T) {
	if len(All()) < 700 {
		t.Fatalf("%d layouts", len(All()))
	}
	for i, l := range All() {
		if l.ID == "" || l.Description == "" {
			t.Errorf("entry %d is empty: %+v", i, l)
		}
		if i > 0 && All()[i-1].ID >= l.ID {
			t.Errorf("not sorted at %q", l.ID)
		}
	}
	for _, id := range []string{"us", "jp", "de", "de(nodeadkeys)", "us(intl)", "ru", "fr(bepo)"} {
		if _, ok := Lookup(id); !ok {
			t.Errorf("no %s", id)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := Validate("keymap", "de(nodeadkeys)"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "xx", "de(", "DE", "us\x00", "../../etc", "de(nodeadkey)"} {
		err := Validate("keymap", bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
		} else if got := err.Error(); len(got) < 10 || got[:6] != "keymap" {
			t.Errorf("%q: error does not name the field: %v", bad, err)
		}
	}
}

func TestForLocale(t *testing.T) {
	for loc, want := range map[string]string{
		"en_US.UTF-8": "us", "en_GB.UTF-8": "gb", "de_DE.UTF-8": "de", "de_AT": "at", "de_CH.UTF-8": "ch",
		"fr_FR.UTF-8": "fr", "fr_BE": "be", "fr_CH": "ch(fr)", "fr_CA": "ca", "ja_JP.UTF-8": "jp", "ko_KR.UTF-8": "kr",
		"ru_RU.UTF-8": "ru", "el_GR": "gr", "he_IL": "il", "ar_EG": "eg", "th_TH": "th", "cs_CZ": "cz", "pl_PL": "pl",
		"it_IT": "it", "es_ES": "es", "es_MX": "latam", "pt_BR": "br", "pt_PT": "pt", "sv_SE": "se", "nb_NO": "no",
		"da_DK": "dk", "fi_FI": "fi", "nl_NL": "nl", "tr_TR": "tr", "hu_HU": "hu", "uk_UA": "ua", "zh_CN": "cn", "zh_TW": "tw",
		"C": "us", "POSIX": "us", "": "us", "C.UTF-8": "us", "xx_YY": "us", "de": "de", "ja_JP.eucJP": "jp", "en_US@euro": "us",
	} {
		got := ForLocale(loc)
		if _, ok := Lookup(got); !ok {
			t.Errorf("%q: %q is not a layout", loc, got)
		}
		if got != want {
			t.Errorf("%q: %q, want %q", loc, got, want)
		}
	}
}

func TestLanguageListHasBothCodes(t *testing.T) {
	for id, want := range map[string][]string{"jp": {"jpn", "ja"}, "de": {"deu", "de"}, "no": {"nor", "nb", "no", "nob", "nno", "nn"}} {
		l, _ := Lookup(id)
		got := map[string]bool{}
		for _, c := range l.LanguageList() {
			got[c] = true
		}
		for _, c := range want {
			if !got[c] {
				t.Errorf("%s: no %q in %v", id, c, l.LanguageList())
			}
		}
	}
}
