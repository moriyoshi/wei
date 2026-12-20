// Package e2e is the end-to-end test harness: Starlark scenarios, run by the
// wei-e2e command against a target (a fake engine, an existing
// host, or the podman test environment). It is a test tool and must never be
// linked into weid or the guest agent (see linkage_test.go).
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// fileOptions let scenarios read like scripts: control flow at the top level
// and reassignment of top-level names. Check and Run share them, so --check
// accepts exactly what a run does.
var fileOptions = &syntax.FileOptions{
	TopLevelControl: true,
	GlobalReassign:  true,
	Set:             true,
	While:           true,
	Recursion:       true,
}

// Meta is what a scenario declares about itself in top-level calls that are
// read statically, before anything runs:
//
//	describe("what it shows")
//	targets("podman", "host")     # where it is meant to run
//	requires("unprivileged")      # capabilities it needs
//
// A scenario that does not name its targets is meant for every target.
type Meta struct {
	Summary  string
	Targets  []string
	Requires []string
}

// Scenario is a parsed scenario file.
type Scenario struct {
	Path string
	// Name is the file name without .star.
	Name string
	Meta Meta
	// Loads are the files it load()s, resolved and absolute.
	Loads []string
	root  string
}

// metaCalls are the builtins that are only read statically.
var metaCalls = map[string]bool{"describe": true, "targets": true, "requires": true}

// Load parses and resolves a scenario file, reads its declarations and
// follows its load() statements. Any structural error, undefined name, unknown
// capability or target, or declaration that isn't a plain top-level call with
// string literals, is an error: this is what e2e-check runs on every scenario.
func Load(path string) (*Scenario, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	sc := &Scenario{Path: abs, Name: strings.TrimSuffix(filepath.Base(abs), ".star")}
	seen := map[string]bool{}
	sc.root = filepath.Dir(abs)
	calls := map[string][]string{} // builtin -> where it is called
	if err := sc.parse(abs, true, seen, calls); err != nil {
		return nil, err
	}
	if err := sc.checkNeeds(calls); err != nil {
		return nil, err
	}
	sort.Strings(sc.Loads)
	if len(sc.Meta.Targets) > 0 {
		for _, t := range sc.Meta.Targets {
			if !contains(KnownTargets, t) {
				return nil, fmt.Errorf("%s: targets(%q): unknown target (known: %s)", path, t, strings.Join(KnownTargets, ", "))
			}
		}
	}
	for _, c := range sc.Meta.Requires {
		if !contains(KnownCaps, c) {
			return nil, fmt.Errorf("%s: requires(%q): unknown capability (known: %s)", path, c, strings.Join(KnownCaps, ", "))
		}
	}
	if sc.Meta.Summary == "" {
		return nil, fmt.Errorf("%s: no describe(...) line: say in one sentence what the scenario shows", path)
	}
	if len(sc.Meta.Targets) == 0 {
		return nil, fmt.Errorf("%s: no targets(...) line: say which targets the scenario is meant for (a scenario that passes on fake says nothing about Incus)", path)
	}
	return sc, nil
}

func (sc *Scenario) parse(path string, top bool, seen map[string]bool, calls map[string][]string) error {
	if seen[path] {
		return nil
	}
	seen[path] = true
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	f, _, err := starlark.SourceProgramOptions(fileOptions, path, src, predeclaredName)
	if err != nil {
		return err
	}
	for _, st := range f.Stmts {
		switch s := st.(type) {
		case *syntax.LoadStmt:
			rel, ok := s.Module.Value.(string)
			if !ok {
				return fmt.Errorf("%s: load() needs a string literal", path)
			}
			p, err := resolveLoad(sc.root, path, rel)
			if err != nil {
				return err
			}
			sc.Loads = append(sc.Loads, p)
			if err := sc.parse(p, false, seen, calls); err != nil {
				return err
			}
		case *syntax.ExprStmt:
			call, ok := s.X.(*syntax.CallExpr)
			if !ok {
				continue
			}
			id, ok := call.Fn.(*syntax.Ident)
			if !ok || !metaCalls[id.Name] {
				continue
			}
			if !top {
				return fmt.Errorf("%s:%d: %s() belongs in the scenario file, not in a loaded library", path, id.NamePos.Line, id.Name)
			}
			args, err := literalStrings(path, id.Name, call)
			if err != nil {
				return err
			}
			switch id.Name {
			case "describe":
				if len(args) != 1 {
					return fmt.Errorf("%s:%d: describe() takes one string", path, id.NamePos.Line)
				}
				sc.Meta.Summary = args[0]
			case "targets":
				sc.Meta.Targets = append(sc.Meta.Targets, args...)
			case "requires":
				sc.Meta.Requires = append(sc.Meta.Requires, args...)
			}
		}
	}
	// A meta call anywhere else would be silently ignored; refuse it.
	var bad error
	syntax.Walk(f, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.CallExpr); ok && bad == nil {
			if id, ok := c.Fn.(*syntax.Ident); ok {
				calls[id.Name] = append(calls[id.Name], fmt.Sprintf("%s:%d", filepath.Base(path), id.NamePos.Line))
			}
			if id, ok := c.Fn.(*syntax.Ident); ok && metaCalls[id.Name] && !isTopLevelStmt(f, c) {
				bad = fmt.Errorf("%s:%d: %s() must be a top-level statement with string literals, because the runner reads it before running anything", path, id.NamePos.Line, id.Name)
			}
		}
		if b, ok := n.(*syntax.BinaryExpr); ok && bad == nil && b.Op == syntax.PERCENT {
			if lit, ok := b.X.(*syntax.Literal); ok && lit.Token == syntax.STRING {
				if err := checkFormat(lit.Value.(string), b.Y); err != nil {
					bad = fmt.Errorf("%s:%d: %v", path, lit.TokenPos.Line, err)
				}
			}
		}
		return true
	})
	return bad
}

func isTopLevelStmt(f *syntax.File, c *syntax.CallExpr) bool {
	for _, st := range f.Stmts {
		if es, ok := st.(*syntax.ExprStmt); ok && es.X == syntax.Expr(c) {
			return true
		}
	}
	return false
}

func literalStrings(path, name string, call *syntax.CallExpr) ([]string, error) {
	var out []string
	for _, a := range call.Args {
		lit, ok := a.(*syntax.Literal)
		if !ok || lit.Token != syntax.STRING {
			return nil, fmt.Errorf("%s:%d: %s() takes string literals only", path, call.Lparen.Line, name)
		}
		out = append(out, lit.Value.(string))
	}
	return out, nil
}

// resolveLoad maps load("lib/spec.star") to a file under the scenarios
// directory (the one holding the scenario file), which it must not leave.
func resolveLoad(root, from, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s: load(%q): paths are relative to the scenarios directory", from, rel)
	}
	p := filepath.Clean(filepath.Join(root, rel))
	if r, err := filepath.Rel(root, p); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s: load(%q) leaves the scenarios directory", from, rel)
	}
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("%s: load(%q): %w", from, rel, err)
	}
	return p, nil
}

// checkNeeds makes a scenario say what it relies on: calling a builtin that
// needs a capability without requires() of it is an error, found here
// rather than as a confusing failure on one of the targets. And a scenario
// meant for the fake target must not require what the fake never has: it
// would be skipped there every time, which is a permanent hole in the count.
func (sc *Scenario) checkNeeds(calls map[string][]string) error {
	for _, d := range builtinDefs() {
		where, used := calls[d.Name]
		if !used || d.Needs == "" || contains(sc.Meta.Requires, d.Needs) {
			continue
		}
		return fmt.Errorf("%s: %s() needs the %q capability: add requires(%q) at the top (called at %s)", sc.Path, d.Name, d.Needs, d.Needs, strings.Join(where, ", "))
	}
	if contains(sc.Meta.Targets, "fake") {
		fake := (&fakeTarget{}).Caps()
		for _, c := range sc.Meta.Requires {
			// The browser is not the fake's: a runner that has podman brings one to any target.
			if c != CapBrowser && fake.Missing(c) != "" {
				return fmt.Errorf("%s: it is meant for the fake target but requires %q, which the fake target never has, so it would be skipped on every run: take fake out of targets(...) or the requirement", sc.Path, c)
			}
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Discover expands arguments (files, or directories holding *.star at their
// top level) into scenario files, sorted.
func Discover(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, a)
			continue
		}
		m, err := filepath.Glob(filepath.Join(a, "*.star"))
		if err != nil {
			return nil, err
		}
		out = append(out, m...)
	}
	sort.Strings(out)
	return out, nil
}

// checkFormat is what the interpreter would say about a `"literal" % args` when it runs, found when the scenarios are
// checked: Starlark's % has no flags, width or precision (`%.1f`, `%-12s` and `%5d` are errors, which a scenario would
// reach only after minutes on a real Incus), and an argument that is a tuple written out must have as many elements as
// the string has conversions.
func checkFormat(format string, args syntax.Expr) error {
	n := 0
	named := false
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i >= len(format) {
			return fmt.Errorf("the format %q ends in a lone %%", format)
		}
		if format[i] == '%' {
			continue
		}
		if format[i] == '(' {
			j := strings.IndexByte(format[i:], ')')
			if j < 0 {
				return fmt.Errorf("the format %q has an unclosed %%(", format)
			}
			i += j + 1
			named = true
			if i >= len(format) {
				return fmt.Errorf("the format %q ends without a conversion", format)
			}
		} else {
			n++
		}
		if !strings.ContainsRune("srdioxXeEfFgGc", rune(format[i])) {
			return fmt.Errorf("the format %q has the conversion %%%c, which Starlark does not know (it has no flags, width or precision: %%.1f, %%-12s and %%5d fail when the line runs; use %%s, %%d or %%f, and pad or round in the script)", format, format[i])
		}
	}
	if named {
		return nil
	}
	for {
		p, ok := args.(*syntax.ParenExpr)
		if !ok {
			break
		}
		args = p.X
	}
	if t, ok := args.(*syntax.TupleExpr); ok && len(t.List) != n {
		return fmt.Errorf("the format %q has %d conversion(s) and %d argument(s)", format, n, len(t.List))
	}
	return nil
}
