package volumes

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// What a machine says about the program that asked is shown to a person as text: no control or invisible formatting character reaches
// the card, and it is short.
func TestAProgramsWordsAreCleanedBeforeTheyAreShown(t *testing.T) {
	p := cleanProgram(&api.VolumeAskProgram{Name: "evil\x1b[2J\u202egpj.exe\n" + strings.Repeat("x", 500), User: "root\r\nadmin\u200b", PID: -5})
	if p == nil || strings.ContainsAny(p.Name+p.User, "\x1b\n\r\u202e\u200b") || len(p.Name) > 64 || len(p.User) > 32 || p.PID != 0 {
		t.Fatalf("%+v", p)
	}
	if cleanProgram(nil) != nil || cleanProgram(&api.VolumeAskProgram{}) != nil {
		t.Error("nothing said is nothing shown")
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{512: "512 bytes", 1 << 20: "1 MiB", 3 << 30: "3 GiB", 1536 << 20: "1.5 GiB", 2 << 40: "2 TiB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
