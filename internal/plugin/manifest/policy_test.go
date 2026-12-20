package manifest

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func TestAdmit(t *testing.T) {
	const fp1, fp2 = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	dig := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	k1, k2 := &Signer{Fingerprint: fp1}, &Signer{Fingerprint: fp2}
	for _, c := range []struct {
		name    string
		p       ThirdParty
		digest  string
		signer  *Signer
		trusted bool
		want    string // the code, or "" for admitted
	}{
		{"any: anything", ThirdParty{Mode: "any"}, other, nil, false, ""},
		{"off", ThirdParty{Mode: "off"}, dig, k1, true, api.CodeThirdPartyDisabled},
		{"require: unsigned", ThirdParty{Mode: "any", RequireSignature: true}, dig, nil, false, api.CodeSignatureRequired},
		{"require: unknown key", ThirdParty{Mode: "any", RequireSignature: true}, dig, k1, false, api.CodeSignatureUnknown},
		{"require: a listed key", ThirdParty{Mode: "any", RequireSignature: true}, dig, k1, true, ""},
		{"allowlist: nothing listed", ThirdParty{Mode: "allowlist"}, dig, nil, false, api.CodeSourceRefused},
		{"allowlist: a listed digest", ThirdParty{Mode: "allowlist", Allow: []string{"sha256:" + dig}}, dig, nil, false, ""},
		{"allowlist: another digest", ThirdParty{Mode: "allowlist", Allow: []string{"sha256:" + dig}}, other, nil, false, api.CodeSourceRefused},
		{"allowlist: a trusted key", ThirdParty{Mode: "allowlist"}, dig, k1, true, ""},
		{"allowlist: an unknown key is no better than none", ThirdParty{Mode: "allowlist"}, dig, k1, false, api.CodeSourceRefused},
		{"allowlist: a key that narrows lets its key in", ThirdParty{Mode: "allowlist", Allow: []string{"key:" + fp1}}, dig, k1, true, ""},
		{"allowlist: a key that narrows keeps the others out", ThirdParty{Mode: "allowlist", Allow: []string{"key:" + fp1}}, dig, k2, true, api.CodeSourceRefused},
		{"allowlist: a digest still lets in what the keys do not", ThirdParty{Mode: "allowlist", Allow: []string{"key:" + fp1, "sha256:" + dig}}, dig, k2, true, ""},
		{"allowlist and require: the digest is not enough", ThirdParty{Mode: "allowlist", RequireSignature: true, Allow: []string{"sha256:" + dig}}, dig, nil, false, api.CodeSignatureRequired},
	} {
		a := c.p.Admit(c.digest, c.signer, c.trusted)
		got := ""
		if a != nil {
			got = a.Code
			if a.Status != 403 || a.Reason == "" {
				t.Errorf("%s: %+v", c.name, a)
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q (%v)", c.name, got, c.want, a)
		}
	}
	if !(ThirdParty{}).HasSource("url") || (ThirdParty{Sources: []string{"file"}}).HasSource("url") || !(ThirdParty{Sources: []string{"url"}}).HasSource("url") {
		t.Error("HasSource")
	}
}
