package vagrantcli

import (
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

// The manual page has a heading for every command that the help shows, every option of each, and nothing that the
// help hides.
func TestManPageHasEveryCommandAndOption(t *testing.T) {
	t.Parallel()
	k, _ := modelOf(t)
	page := ManPage(k, "wei", "1.2.3", "2026-01-02").Roff()
	roffName := func(s string) string { return strings.ReplaceAll(s, "-", `\-`) }
	// section is the text under one command's heading.
	section := func(path string) string {
		_, rest, _ := strings.Cut(page, ".SS \""+path+"\"\n")
		for _, stop := range []string{"\n.SS ", "\n.SH "} {
			if j := strings.Index(rest, stop); j >= 0 {
				rest = rest[:j]
			}
		}
		return rest
	}
	walk(k.Model.Node, "", func(path string, n *kong.Node) {
		if n.Hidden {
			if strings.Contains(page, ".SS \""+path+"\"") {
				t.Errorf("the page has the hidden command %s", path)
			}
			return
		}
		if !strings.Contains(page, ".SS \""+path+"\"") {
			t.Errorf("the page has no section for %s", path)
		}
		for _, f := range n.Flags {
			if f.Hidden {
				if strings.Contains(section(path), `\fB\-\-`+roffName(f.Name)+`\fR`) {
					t.Errorf("%s: the page has the hidden option --%s", path, f.Name)
				}
				continue
			}
			if want := `\fB\-\-` + roffName(f.Name) + `\fR`; !strings.Contains(section(path), want) {
				t.Errorf("%s: the page lacks --%s", path, f.Name)
			}
		}
	})
	for _, want := range []string{`.TH "WEI" 1 "2026-01-02" "wei 1.2.3"`, `\fB\-\-no\-color\fR`, `weid(8)`, "WEI_SOCKET", ".SH \"SEE ALSO\""} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}
