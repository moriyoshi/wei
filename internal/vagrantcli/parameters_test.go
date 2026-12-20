package vagrantcli

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// A team entry with a required parameter (zone), an optional one (size) and a multi-line one (note): the CLI asks for what a machine that is
// about to be made lacks.
const needsEntry = `name: needs
title: Needs
description: A service that asks for an answer.
licence: MIT
upstream: https://example.org/
versions:
  - version: "1"
    default: true
type: container
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:
  - deb.debian.org:80,443
build:
  - name: install
    run: |
      #!/bin/sh
      echo hi
lifecycle:
  launcher:
    unit: demo.service
  ready:
    tcp: 5432
  data: /var/lib/demo
  hooks:
    first_start: { script: first-start.sh }
service:
  ports:
    - { guest: 5432, name: demo }
  credentials:
    volume: "{{machine}}-credentials"
    files:
      password: "{{password}}"
      zone: "{{zone}}"
  connection: "demo://{{host}}:{{port}}/{{zone}}"
parameters:
  - name: zone
    title: Zone
    description: Where it runs.
    required: true
    pattern: "^[a-z]{2,8}$"
  - name: size
    default: small
    pattern: "^[a-z]+$"
  - name: note
    default: ""
    pattern: "^(?s:.*)$"
    max_length: 4096
    multiline: true
`

func startNeedsRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "needs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"entry.yaml": needsEntry, "first-start.sh": "#!/bin/sh\necho \"zone is $(cat \"$WEI_PARAMETERS_DIR/zone\")\"\n"} {
		if err := os.WriteFile(filepath.Join(dir, "needs", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return startRigWith(t, func(o *daemon.Options) { o.CatalogDir = dir })
}

func needs(name string, ps ...vagrantfile.Parameter) vagrantfile.Machine {
	m := machine(name)
	m.Box = "catalog/needs"
	m.Line = 3
	m.Parameters = ps
	return m
}

func paramValues(t *testing.T, r *rig, p *run, machine string) map[string]string {
	t.Helper()
	vs, err := r.cl.Volumes(t.Context(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		if string(v.Name) == machine+"-parameters" {
			out := map[string]string{}
			for _, f := range v.Files {
				out[f.Key] = ""
			}
			return out
		}
	}
	t.Fatalf("no parameters volume of %s in %+v", machine, vs)
	return nil
}

// Without a terminal a missing required parameter is refused before anything is made, naming every one with the line to add; -P gives it.
func TestAMissingRequiredParameterIsRefusedWithoutATerminal(t *testing.T) {
	t.Parallel()
	r := startNeedsRig(t)
	db, web := needs("db"), needs("web", param("zone", "east"))
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{db, web}})
	bad := p.do("up")
	if bad.code == 0 {
		t.Fatalf("it was taken:\n%s", bad.out)
	}
	all := bad.out + bad.errOut
	contains(t, "the refusal", all, `machine "db" (catalog/needs): 1 required parameter has no answer`, `i.parameter "zone", "VALUE"`, "up -P db.zone=VALUE", "(Vagrantfile:3)")
	lacks(t, "the refusal", all, `machine "web"`)
	// Nothing was made.
	if st := p.must("status").out; strings.Contains(st, "running") {
		t.Fatalf("a machine runs:\n%s", st)
	}
	// -P gives the answer; the file of the volume has it.
	ok := p.must("up", "-P", "db.zone=east")
	lacks(t, "up", ok.out+ok.errOut, "no answer")
	if got := paramValues(t, r, p, "db"); len(got) != 3 || got["zone"] != "" {
		t.Fatalf("%v", got)
	}
}

func TestParameterFlagsAreChecked(t *testing.T) {
	t.Parallel()
	r := startNeedsRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db"), needs("web", param("zone", "east"))}})
	for args, want := range map[string]string{
		"-P zone=east":                    "say which machine",
		"-P noequals":                     "MACHINE.NAME=VALUE",
		"-P db.Zone=east":                 "is not a parameter name",
		"-P db.zone=east -P db.zone=west": "is given twice",
		"-P other.zone=east":              `the Vagrantfile has no machine "other"`,
	} {
		bad := p.do(append([]string{"up"}, strings.Fields(args)...)...)
		if bad.code == 0 {
			t.Errorf("%s was taken", args)
			continue
		}
		contains(t, args, bad.out+bad.errOut, want)
	}
	// -P for a machine that this command doesn't bring up.
	bad := p.do("up", "web", "-P", "db.zone=east")
	if bad.code == 0 {
		t.Fatal("-P for another machine was taken")
	}
	contains(t, "the refusal", bad.out+bad.errOut, "not one that this command brings up")
	// The daemon's check names the -P as the source.
	bad = p.do("up", "db", "-P", "db.zone=EAST", "-P", "db.colour=x")
	if bad.code == 0 {
		t.Fatal("a bad answer was taken")
	}
	contains(t, "the refusal", bad.out+bad.errOut, `the parameter "zone" (given with -P or asked for)`, "does not match")
	lacks(t, "the refusal", bad.out+bad.errOut, `"EAST"`)
}

// On a terminal the CLI asks for a required parameter, checks the answer, asks again for a bad one (three tries), and asks for the optional ones
// only with --ask-all.
func TestRequiredParametersAreAskedForOnATerminal(t *testing.T) {
	t.Parallel()
	r := startNeedsRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db")}})
	p.tty, p.stdin = true, "EAST\neast\n"
	up := p.must("up")
	all := up.out + up.errOut
	contains(t, "up", all, "Where it runs.", "db.zone: Zone (required): ", "The answer does not match ^[a-z]{2,8}$.")
	lacks(t, "up", all, "db.size", "db.note")
	if got := paramValues(t, r, p, "db"); len(got) != 3 {
		t.Fatalf("%v", got)
	}
	// Three bad answers: nothing is made.
	q := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db")}})
	q.tty, q.stdin = true, "A\nB\nC\neast\n"
	bad := q.do("up")
	if bad.code == 0 {
		t.Fatalf("three bad answers were taken:\n%s", bad.out)
	}
	contains(t, "the refusal", bad.out+bad.errOut, "three answers were refused; nothing was made")
	if st := q.must("status").out; strings.Contains(st, "running") {
		t.Fatalf("a machine runs:\n%s", st)
	}
	// The input ends: no answer, nothing made.
	e := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db")}})
	e.tty, e.stdin = true, ""
	bad = e.do("up")
	contains(t, "the refusal", bad.out+bad.errOut, "no answer was given")
	// --ask-all asks for the others; an empty answer takes the default.
	a := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"))}})
	a.tty, a.stdin = true, "\nbig\n"
	up = a.must("up", "--ask-all")
	contains(t, "up", up.out+up.errOut, "db.size: size (default small): ", "db.note: note (default \"\"): ")
	lacks(t, "up", up.out+up.errOut, "db.zone")
	// --ask-all needs a terminal.
	n := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"))}})
	bad = n.do("up", "--ask-all")
	if bad.code == 0 {
		t.Fatal("--ask-all without a terminal was taken")
	}
	contains(t, "the refusal", bad.out+bad.errOut, "--ask-all asks on a terminal")
	// --no-tty never asks, even on a terminal.
	z := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db")}})
	z.tty, z.stdin = true, "east\n"
	bad = z.do("--no-tty", "up")
	if bad.code == 0 {
		t.Fatal("--no-tty asked")
	}
	contains(t, "the refusal", bad.out+bad.errOut, "no answer")
}

// A machine that exists is not asked again, and a changed answer for it is refused.
func TestAMachineThatExistsIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	r := startNeedsRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"))}})
	p.must("up")
	// The Vagrantfile now says nothing about zone: the machine keeps its answer, and nobody is asked.
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db")}}
	p.tty, p.stdin = true, ""
	again := p.must("up")
	lacks(t, "up", again.out+again.errOut, "db.zone")
	// Another value is refused, naming the parameter and both values.
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "west"))}}
	bad := p.do("up")
	if bad.code == 0 {
		t.Fatal("a changed answer was taken")
	}
	contains(t, "the refusal", bad.out+bad.errOut, "parameters/zone", `"east"`, `"west"`)
	// A required parameter with a changed -P is refused the same way.
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"))}}
	bad = p.do("up", "-P", "db.zone=west")
	if bad.code == 0 {
		t.Fatal("-P changed an answer")
	}
}

// from_env and from_file are read by the CLI where it runs; a missing variable or a bad file is refused naming the line.
func TestParametersFromTheEnvironmentAndFiles(t *testing.T) {
	t.Parallel()
	r := startNeedsRig(t)
	one := needs("db", vagrantfile.Parameter{Name: "zone", FromEnv: "NEEDS_ZONE", Line: 6})
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{one}})
	bad := p.do("up")
	if bad.code == 0 {
		t.Fatal("an unset variable was taken")
	}
	contains(t, "the refusal", bad.out+bad.errOut, "Vagrantfile:6", "from_env", "NEEDS_ZONE is not set")
	p.env = map[string]string{"NEEDS_ZONE": "east"}
	p.must("up")
	// A file: text with one trailing newline removed, and a binary file as base64.
	if err := os.WriteFile(filepath.Join(p.dir, "note.txt"), []byte("line one\nline two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := []byte{0, 1, 2, 0xff, 0xfe}
	if err := os.WriteFile(filepath.Join(p.dir, "store.bin"), bin, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "big.txt"), []byte(strings.Repeat("x", 4097)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "binary.txt"), bin, 0o600); err != nil {
		t.Fatal(err)
	}
	q := r.project(&vagrantfile.Config{})
	for name, c := range map[string]struct {
		pm   vagrantfile.Parameter
		want string
	}{
		"missing":   {vagrantfile.Parameter{Name: "note", FromFile: "nope.txt", Line: 9}, "Vagrantfile:9"},
		"directory": {vagrantfile.Parameter{Name: "note", FromFile: ".", Line: 9}, "is not a regular file"},
		"big":       {vagrantfile.Parameter{Name: "note", FromFile: "big.txt", Line: 9}, "4096"},
		"binary":    {vagrantfile.Parameter{Name: "note", FromFile: "binary.txt", Line: 9}, `encoding: "base64"`},
	} {
		os.WriteFile(filepath.Join(q.dir, "x"), nil, 0o600)
		for _, f := range []string{"big.txt", "binary.txt"} {
			b, _ := os.ReadFile(filepath.Join(p.dir, f))
			os.WriteFile(filepath.Join(q.dir, f), b, 0o600)
		}
		q.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"), c.pm)}}
		res := q.do("up")
		if res.code == 0 {
			t.Errorf("%s: taken", name)
			continue
		}
		contains(t, name, res.out+res.errOut, c.want)
	}
	// What the CLI reads is in the spec the daemon holds (the note is a file of the volume).
	for f, b := range map[string][]byte{"note.txt": []byte("line one\nline two\n"), "store.bin": bin} {
		os.WriteFile(filepath.Join(q.dir, f), b, 0o600)
	}
	q.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"),
		vagrantfile.Parameter{Name: "note", FromFile: "note.txt", Line: 9}, vagrantfile.Parameter{Name: "size", FromFile: "store.bin", Encoding: "base64", Line: 10})}}
	bad = q.do("up")
	// size takes lowercase letters only: base64 of the bytes is refused by the pattern, naming the line of the parameter.
	if bad.code == 0 {
		t.Fatal("a value that does not match was taken")
	}
	contains(t, "the refusal", bad.out+bad.errOut, `Vagrantfile:10: i.parameter "size"`)
	lacks(t, "the refusal", bad.out+bad.errOut, base64.StdEncoding.EncodeToString(bin))
	q.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{needs("db", param("zone", "east"), vagrantfile.Parameter{Name: "note", FromFile: "note.txt", Line: 9})}}
	q.must("up")
	spec, err := r.cl.GetEnvironmentSpec(t.Context(), envNameOf(t, q))
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Machines[0].Parameters["note"]; got != "line one\nline two" {
		t.Fatalf("the file's text, less its last line break: %q", got)
	}
}

func TestReadParameterFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a", []byte("text\n"))
	write("crlf", []byte("text\r\n"))
	write("two", []byte("text\n\n"))
	write("empty", nil)
	write("bin", []byte{0xff, 0x00})
	write("max", []byte(strings.Repeat("a", 4096)))
	write("over", []byte(strings.Repeat("a", 4097)))
	if err := os.Symlink("a", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, enc, want, err string }{
		{"a", "", "text", ""}, {"crlf", "", "text", ""}, {"two", "", "text\n", ""}, {"empty", "", "", ""}, {"link", "", "text", ""},
		{"bin", "base64", "/wA=", ""}, {"max", "", strings.Repeat("a", 4096), ""}, {"bin", "", "", "not UTF-8"}, {"over", "", "", "4096"},
		{"nope", "", "", "no such file"}, {".", "", "", "not a regular file"},
		{filepath.Join(dir, "a"), "", "text", ""},
	} {
		got, err := readParameterFile(dir, c.name, c.enc)
		switch {
		case c.err == "" && (err != nil || got != c.want):
			t.Errorf("%s: %q %v", c.name, got, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: want %q, got %v", c.name, c.err, err)
		}
	}
}
