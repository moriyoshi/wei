package e2e

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"go.starlark.net/lib/json"
	"go.starlark.net/starlark"
)

// builtinFn is the shape of every scenario builtin.
type builtinFn func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error)

// builtinDef describes one builtin. The table of them (builtinTable) is the
// single place builtins are registered: the names the resolver accepts, the
// predeclared values a run gets and the reference in .agents/docs/testing.md all come
// from it, so none of them can drift from the others.
type builtinDef struct {
	Name  string
	Usage string // signature, as the docs show it
	Doc   string
	// Needs is a capability the target must have for the builtin to work. A
	// scenario that calls it without requires(Needs) fails --check.
	Needs string
	// CanFail: the builtin accepts expect_fail=... and then returns the
	// failure (as a dict with failed=True) instead of failing the scenario.
	// Set for every builtin that is not Static by builtinDefs.
	CanFail bool
	// API: the builtin accepts client="name", a client made with api_client.
	API bool
	// Static builtins only mean something to the runner, which reads them
	// before running; at run time they do nothing.
	Static bool
	Fn     builtinFn
}

var (
	tableOnce sync.Once
	table     []builtinDef
	tableIdx  map[string]*builtinDef
)

func builtinDefs() []builtinDef {
	tableOnce.Do(func() {
		for _, group := range [][]builtinDef{metaBuiltins(), apiBuiltins(), opBuiltins(), followerBuiltins(), hostBuiltins(), cliBuiltins(), daemonBuiltins(), miscBuiltins(), netBuiltins(), screenBuiltins(), mcpBuiltins(), mcpWebBuiltins(), browserBuiltins(), pageScreenBuiltins(), textBuiltins(), tailnetBuiltins(), egressBuiltins(), gitOriginBuiltins(), sshAgentBuiltins(), introspectBuiltins(), pluginBuiltins(), jobBuiltins(), otlpBuiltins(), obiBuiltins(), plugin3pBuiltins(), volumeBuiltins(), usbBuiltins(), catalogBuiltins()} {
			table = append(table, group...)
		}
		sort.SliceStable(table, func(i, j int) bool { return table[i].Name < table[j].Name })
		// Anything that can fail can be expected to: only what the runner
		// reads before the run cannot.
		for i := range table {
			table[i].CanFail = !table[i].Static
		}
		tableIdx = map[string]*builtinDef{}
		for i := range table {
			if _, dup := tableIdx[table[i].Name]; dup {
				panic("e2e: builtin registered twice: " + table[i].Name)
			}
			tableIdx[table[i].Name] = &table[i]
		}
	})
	return table
}

// Constants every scenario sees besides the builtins.
var constantNames = []string{"TARGET", "CAPS", "SCENARIO", "RUN_ID", "json"}

// predeclaredName is the resolver's test for a global a scenario may use.
func predeclaredName(n string) bool {
	builtinDefs()
	if _, ok := tableIdx[n]; ok {
		return true
	}
	for _, c := range constantNames {
		if c == n {
			return true
		}
	}
	return false
}

// BuiltinNames lists the registered builtins.
func BuiltinNames() []string {
	var out []string
	for _, d := range builtinDefs() {
		out = append(out, d.Name)
	}
	return out
}

// BuiltinDocs returns the table, for the reference in the docs and its test.
func BuiltinDocs() []builtinDef { return builtinDefs() }

// predeclared returns the globals for one run.
func (s *Session) predeclared() (starlark.StringDict, error) {
	d := starlark.StringDict{}
	for _, def := range builtinDefs() {
		d[def.Name] = s.wrap(def)
	}
	caps := starlark.NewDict(len(s.caps))
	for _, name := range KnownCaps {
		_ = caps.SetKey(starlark.String(name), starlark.Bool(s.caps.Missing(name) == ""))
	}
	d["CAPS"] = caps
	d["TARGET"] = starlark.String(s.target.Name())
	d["SCENARIO"] = starlark.String(s.sc.Name)
	d["RUN_ID"] = starlark.String(s.cfg.RunID)
	d["json"] = json.Module
	return d, nil
}

// StepError is a builtin's failure, with where it happened and the last API
// exchange, so that the report can say which line failed and what the server said.
type StepError struct {
	Builtin string
	Pos     string
	Err     error
	X       *Exchange
}

func (e *StepError) Error() string { return fmt.Sprintf("%s: %s(): %v", e.Pos, e.Builtin, e.Err) }
func (e *StepError) Unwrap() error { return e.Err }

// skipSignal is how skip() ends a scenario.
type skipSignal struct{ Reason string }

func (e *skipSignal) Error() string { return "skipped: " + e.Reason }

// failure is an error that expect_fail can turn into a value.
type failure struct {
	Msg    string
	Status int
	Value  *starlark.Dict // extra fields for the returned dict
}

func (f *failure) Error() string { return f.Msg }

func takeKw(kwargs []starlark.Tuple, name string) (starlark.Value, []starlark.Tuple) {
	for i, kv := range kwargs {
		if string(kv[0].(starlark.String)) == name {
			rest := append(append([]starlark.Tuple{}, kwargs[:i]...), kwargs[i+1:]...)
			return kv[1], rest
		}
	}
	return nil, kwargs
}

// wrap turns a definition into the starlark builtin, adding what every
// builtin shares: position tracking, expect_fail, client selection and the
// capability check.
func (s *Session) wrap(def builtinDef) *starlark.Builtin {
	return starlark.NewBuiltin(def.Name, func(th *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		pos := "?"
		if th.CallStackDepth() > 1 {
			p := th.CallFrame(1).Pos
			pos = fmt.Sprintf("%s:%d", filepath.Base(p.Filename()), p.Line)
		}
		var expect starlark.Value
		if def.CanFail {
			expect, kwargs = takeKw(kwargs, "expect_fail")
		}
		prevClient := s.useClient
		defer func() { s.useClient = prevClient }()
		if def.API {
			var cl starlark.Value
			if cl, kwargs = takeKw(kwargs, "client"); cl != nil {
				name, ok := starlark.AsString(cl)
				if !ok {
					return nil, fmt.Errorf("client must be a string")
				}
				s.useClient = name
			}
		}
		fail := func(err error) error {
			var sk *skipSignal
			if errors.As(err, &sk) {
				return err
			}
			return &StepError{Builtin: def.Name, Pos: pos, Err: err, X: s.lastExchange()}
		}
		if def.Needs != "" {
			if why := s.caps.Missing(def.Needs); why != "" {
				return nil, fail(fmt.Errorf("needs the %q capability, which this target lacks (%s)", def.Needs, why))
			}
		}
		s.resetRecorders()
		if !def.Static {
			s.logf("%s: %s()", pos, def.Name)
		}
		v, err := def.Fn(s, th, args, kwargs)
		if expect != nil {
			return s.expectFail(def, expect, v, err, fail)
		}
		if err != nil {
			return nil, fail(err)
		}
		if v == nil {
			v = starlark.None
		}
		return v, nil
	})
}

// expectFail checks that a builtin failed the way the scenario said, and
// returns the failure as a value so the scenario can look at it.
func (s *Session) expectFail(def builtinDef, expect, v starlark.Value, err error, fail func(error) error) (starlark.Value, error) {
	if err == nil {
		return nil, fail(errors.New("expected it to fail, but it succeeded"))
	}
	var sk *skipSignal
	if errors.As(err, &sk) {
		return nil, err
	}
	msg := err.Error()
	status := 0
	var out *starlark.Dict
	var f *failure
	if errors.As(err, &f) {
		status = f.Status
		out = f.Value
	}
	if status == 0 {
		status = statusOf(err)
	}
	if out == nil {
		out = starlark.NewDict(4)
	}
	_ = out.SetKey(starlark.String("failed"), starlark.True)
	_ = out.SetKey(starlark.String("error"), starlark.String(msg))
	_ = out.SetKey(starlark.String("http_status"), starlark.MakeInt(status))
	switch want := expect.(type) {
	case starlark.Bool:
		if !bool(want) {
			return nil, fail(err)
		}
	case starlark.String:
		if !strings.Contains(msg, string(want)) {
			return nil, fail(fmt.Errorf("it failed, but not as expected: wanted %q in the error, got: %s", string(want), msg))
		}
	case starlark.Int:
		n, _ := want.Int64()
		if int64(status) != n {
			return nil, fail(fmt.Errorf("it failed, but not as expected: wanted HTTP status %d, got %d: %s", n, status, msg))
		}
	default:
		return nil, fail(fmt.Errorf("expect_fail takes True, a string that the error must contain, or an HTTP status; got %s", expect.Type()))
	}
	s.logf("  failed as expected: %s", firstLine(msg))
	return out, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
