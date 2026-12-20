package main

import (
	"bytes"
	"debug/elf"
	"debug/pe"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/embedded"
)

// The agent runs in guests of unknown distributions (glibc, musl, or none that we
// know), so it needs no C library. Building with CGO_ENABLED=0 is not enough to
// keep that: a package can bring translated native code as .syso files and import
// the C library with cgo_import_dynamic directives, and such a build succeeds.
// Only the runtime packages of Go itself may have them.
func TestAgentIsBuiltWithoutNativeCode(t *testing.T) {
	for _, target := range [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}} {
		cmd := exec.Command("go", "list", "-deps", "-f",
			`{{if not .Standard}}{{with .CgoFiles}}{{$.ImportPath}} uses cgo: {{.}}{{"\n"}}{{end}}{{with .SysoFiles}}{{$.ImportPath}} has native code: {{.}}{{"\n"}}{{end}}{{end}}{{if eq .ImportPath "runtime/cgo"}}runtime/cgo is linked{{"\n"}}{{end}}`,
			".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target[0], "GOARCH="+target[1], "GOFLAGS=")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: go list: %v\n%s", target, err, stderr.String())
		}
		if s := strings.TrimSpace(string(out)); s != "" {
			t.Errorf("%v: the agent must not contain native code:\n%s", target, s)
		}
	}
}

// What the daemon hands to guests has no dynamic loader and no library to load.
func TestEmbeddedAgentNeedsNoLibrary(t *testing.T) {
	seen := 0
	if b, err := embedded.BinaryFor(api.OSLinux); err == nil {
		seen++
		f, err := elf.NewFile(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC {
				t.Errorf("the Linux agent has a %v segment: it needs a dynamic loader", p.Type)
			}
		}
		if libs, _ := f.ImportedLibraries(); len(libs) > 0 {
			t.Errorf("the Linux agent needs %v", libs)
		}
	}
	if b, err := embedded.BinaryFor(api.OSWindows); err == nil {
		seen++
		f, err := pe.NewFile(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		// debug/pe's ImportedLibraries is not implemented; a symbol is "name:library".
		syms, err := f.ImportedSymbols()
		if err != nil {
			t.Fatal(err)
		}
		if len(syms) == 0 {
			t.Error("no import of the Windows agent could be read: this check proves nothing")
		}
		for _, s := range syms {
			_, lib, _ := strings.Cut(s, ":")
			if !strings.EqualFold(lib, "kernel32.dll") {
				t.Errorf("the Windows agent imports %s: only kernel32.dll is expected", s)
			}
		}
	}
	if seen == 0 {
		t.Skip("no agent is embedded: run `make agent` first")
	}
}
