package vagrantfile

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// loaderRB is the Ruby program that evaluates the Vagrantfile (see loader.rb). The
// built-in Ruby and the computer's Ruby run the same one.
//
//go:embed loader.rb
var loaderRB string

// Options says what to evaluate.
type Options struct {
	Path string   // the Vagrantfile
	Args []string // ARGV as the Vagrantfile sees it: the CLI's own arguments
	// Ruby is the Ruby of the computer that must run the Vagrantfile (a path, or a
	// name to look for in PATH). When it is set, the built-in Ruby is not used.
	Ruby string
	// Interpreter is "builtin" (the default: the built-in Ruby, and the computer's
	// Ruby for a Vagrantfile that needs more), "host" (the computer's Ruby
	// only) or a path to a Ruby. "" is WEI_RUBY, then "builtin".
	// "builtin-only" is the built-in Ruby without the computer's Ruby as a second
	// chance; it is for tests.
	Interpreter string
	Out         io.Writer // where the Vagrantfile's own puts and warn go; nil discards them
	// Stdin is the Vagrantfile's standard input; nil is empty (/dev/null).
	Stdin io.Reader
	// Env is the Vagrantfile's ENV, as "KEY=value"; nil is the environment of
	// this process.
	Env []string
}

// Error is a Vagrantfile that failed: a syntax error, an exception, an
// unmet Vagrant.require_version, or a call to exit. A Vagrantfile that is
// merely not supported is not an Error: its settings are in Config.Problems.
type Error struct {
	// Kind is "syntax", "exception", "require_version", "exit", "builtin" (the
	// Vagrantfile needs more than the built-in Ruby has) or "loader" (a bug in the loader).
	Kind string `json:"kind"`
	// Class is the Ruby class of the exception.
	Class   string `json:"class"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
	// Backtrace has the frames in the user's own files, innermost first, with
	// no frame of Ruby's libraries or of the loader.
	Backtrace []string `json:"backtrace,omitempty"`
}

func (e *Error) Error() string {
	var b strings.Builder
	if e.File != "" {
		b.WriteString(e.File)
		if e.Line > 0 {
			fmt.Fprintf(&b, ":%d", e.Line)
		}
		b.WriteString(": ")
	}
	b.WriteString(e.Message)
	if e.Kind == "exception" && e.Class != "" {
		fmt.Fprintf(&b, " (%s)", e.Class)
	}
	return b.String()
}

// maxResult limits what we read from the loader.
const maxResult = 64 << 20

type envelope struct {
	OK     bool    `json:"ok"`
	Config *Config `json:"config"`
	Error  *Error  `json:"error"`
}

// EnvInterpreter is the environment variable that chooses the Ruby.
const EnvInterpreter = "WEI_RUBY"

// Load evaluates a Vagrantfile.
func Load(ctx context.Context, o Options) (*Config, error) {
	path, err := filepath.Abs(o.Path)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(path); err != nil {
		return nil, err
	} else if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory, not a Vagrantfile", path)
	}
	mode := o.Interpreter
	if o.Ruby != "" {
		mode = "host"
	} else if mode == "" {
		mode = os.Getenv(EnvInterpreter)
	}
	switch mode {
	case "", "builtin":
		return loadBuiltin(ctx, o, path, true)
	case "builtin-only":
		return loadBuiltin(ctx, o, path, false)
	case "host":
		return loadHost(ctx, o, path)
	default:
		o.Ruby = mode
		return loadHost(ctx, o, path)
	}
}

// loadBuiltin runs the Vagrantfile in the built-in Ruby. When that doesn't have
// what the Vagrantfile needs, and the Vagrantfile has not yet done anything that
// can't be done twice (run a command, written a file, read its input), it runs
// again with the computer's Ruby, if there is one.
func loadBuiltin(ctx context.Context, o Options, path string, fallback bool) (*Config, error) {
	res, err := runBuiltin(ctx, o, path)
	if errors.Is(err, errBuiltinUnavailable) {
		return loadHost(ctx, o, path)
	}
	if err != nil && res == nil {
		return nil, err
	}
	if res != nil && res.flush != nil && ctx.Err() == nil {
		// Whatever comes next, the held output is shown unless another Ruby starts over.
		defer func() {
			if !res.fellBack {
				res.flush()
			}
		}()
	}
	var need string
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case res != nil && len(res.missing) > 0:
		need = joinNames(res.missing)
	case err == nil && res.env != nil && !res.env.OK && res.env.Error != nil &&
		(res.env.Error.Kind == "syntax" || res.env.Error.Class == "LoadError" || res.env.Error.Class == "RegexpError"):
		// A syntax that mruby doesn't have, a library that it doesn't know or a regular
		// expression that its engine can't read: the computer's Ruby reads the real error,
		// the real library or the real expression.
		need = "weak"
	}
	if need == "" {
		if err != nil {
			return nil, err
		}
		return res.result()
	}
	// The built-in Ruby is not enough.
	if fallback && !res.committed {
		if exe, lerr := exec.LookPath(hostRubyName(o)); lerr == nil {
			o.Ruby = exe
			res.fellBack = true
			return loadHost(ctx, o, path)
		}
	}
	if need == "weak" {
		// It is probably a mistake in the Vagrantfile; say what the built-in Ruby said.
		e := *res.env.Error
		if e.Kind == "syntax" {
			e.Message += " (read by the built-in Ruby, which understands less than Ruby does: with a Ruby installed, " + EnvInterpreter + "=host gives Ruby's own message)"
		}
		return nil, &e
	}
	return nil, &Error{
		Kind: "builtin", Class: "NotImplementedError", File: path,
		Message:   builtinMissingMessage(need, res.committed, hostRubyName(o)),
		Backtrace: nil,
	}
}

func builtinMissingMessage(need string, committed bool, ruby string) string {
	m := "the Vagrantfile needs more than the built-in Ruby has: " + need + "."
	if committed {
		return m + " It had already run a command, written a file or read its input, so it can't be started again with the computer's Ruby. " +
			"Set " + EnvInterpreter + "=host to use the computer's Ruby (Ruby 2.7 or newer) from the start."
	}
	return m + " Install Ruby 2.7 or newer (for example `sudo apt install ruby`) and the computer's Ruby is used for this Vagrantfile, " +
		"or set " + EnvInterpreter + "=host to always use it."
}

func (r *outcome) result() (*Config, error) {
	env := r.env
	if !env.OK {
		if env.Error == nil {
			return nil, errors.New("the Vagrantfile loader failed without saying why")
		}
		return nil, env.Error
	}
	if env.Config == nil {
		return nil, errors.New("the Vagrantfile loader returned no configuration")
	}
	return env.Config, nil
}
