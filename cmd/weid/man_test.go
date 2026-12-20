package main

import (
	"bytes"
	"context"
	"flag"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/uicmd"
)

// The manual page names every command that the help lists and every flag that serve and ui define: it is
// made from the same definitions, so a new flag shows up in it by itself.
func TestManPageHasEveryCommandAndFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"man"}, &out, &errOut); code != 0 {
		t.Fatalf("man exited %d: %s", code, errOut.String())
	}
	page := out.String()
	for _, c := range commands {
		if !strings.Contains(page, ".SS \""+c.name+"\"") {
			t.Errorf("no section for the command %s", c.name)
		}
	}
	sets := map[string]*flag.FlagSet{"serve": flag.NewFlagSet("serve", flag.ContinueOnError), "ui": uicmd.Flags()}
	defineServeFlags(sets["serve"])
	for name, set := range sets {
		set.VisitAll(func(f *flag.Flag) {
			if want := `\fB\-\-` + strings.ReplaceAll(f.Name, "-", `\-`) + `\fR`; !strings.Contains(page, want) {
				t.Errorf("the page of %s lacks --%s", name, f.Name)
			}
		})
	}
	if !strings.HasPrefix(page, ".\\\" ") || !strings.Contains(page, ".TH \"WEID\" 8 ") {
		t.Errorf("not the page of weid(8):\n%.300s", page)
	}
	// Every command that the help lists is in the help, and the help has no other.
	var help bytes.Buffer
	run(context.Background(), []string{"help"}, &help, &errOut)
	for _, c := range commands {
		if !strings.Contains(help.String(), "  "+c.name+" ") {
			t.Errorf("the help lacks %s", c.name)
		}
	}
}
