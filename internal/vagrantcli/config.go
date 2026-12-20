package vagrantcli

import (
	"errors"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// project finds the Vagrantfile's folder once.
func (s *session) project() (*project, error) {
	if !s.projSet {
		s.proj, s.projErr = s.findProject()
		s.projSet = true
	}
	return s.proj, s.projErr
}

// config evaluates the Vagrantfile once. Warnings are printed once. Problems
// make it an error whose message lists each as file:line.
func (s *session) config(strict bool) (*vagrantfile.Config, error) {
	if !s.loaded {
		s.loaded = true
		proj, err := s.project()
		if err != nil {
			s.cfgErr = err
			return nil, err
		}
		// The Vagrantfile's own output mustn't break output that is data.
		out := s.a.Stdout
		if s.ui.mr || dataCommands[s.cmdName()] {
			out = s.a.Stderr
		}
		cfg, err := s.a.Loader(s.ctx, vagrantfile.Options{Path: proj.File, Args: s.args, Out: out})
		switch {
		case errors.Is(err, vagrantfile.ErrNoRuby):
			// Only a Ruby that was asked for by name ends here: without WEI_RUBY
			// the built-in Ruby reads the Vagrantfile.
			s.cfgErr = failf("The Ruby that %s asks for can't be used (%v). Install Ruby 2.7 or newer (for example `sudo apt install ruby`) or change %s, or unset it to use the Ruby that is built into wei.", vagrantfile.EnvInterpreter, err, vagrantfile.EnvInterpreter)
		case err != nil:
			s.cfgErr = s.loadFailure(proj, err)
		default:
			s.cfg = cfg
			for _, w := range cfg.Warnings {
				s.ui.Warn("", s.problemLine(w))
			}
			s.ui.mask.Add(cfg.Sensitive...)
			if len(cfg.Problems) > 0 {
				lines := make([]string, len(cfg.Problems))
				for i, p := range cfg.Problems {
					lines[i] = s.problemLine(p)
				}
				// The user should see everything at once, so what the mapping
				// can't honour is listed too.
				if len(cfg.Machines) > 0 {
					m, probs := s.mapConfig(proj, cfg, true)
					if m != nil {
						m.cleanup()
					}
					lines = append(lines, probs...)
				}
				s.cfgErr = failf("%s\n%s", plural(len(lines), "problem", "problems")+" in the Vagrantfile; nothing was sent to the daemon:", strings.Join(lines, "\n"))
			}
		}
	}
	if s.cfgErr != nil {
		return nil, s.cfgErr
	}
	return s.cfg, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// problemLine formats a problem as file:line: setting: message.
func (s *session) problemLine(p vagrantfile.Problem) string {
	where := s.display(p.File)
	if p.File == "" && s.proj != nil {
		where = s.display(s.proj.File)
	}
	if p.Line > 0 {
		where += ":" + strconv.Itoa(p.Line)
	}
	parts := []string{where}
	if p.Setting != "" {
		parts = append(parts, p.Setting)
	}
	parts = append(parts, p.Message)
	return strings.Join(parts, ": ")
}

// dataCommands print data on their standard output, so the Vagrantfile's own
// output goes to the standard error for them.
var dataCommands = map[string]bool{"ssh-config": true, "ssh": true, "port": true, "status": true, "global-status": true, "version": true, "box": true}

// loadFailure explains a Vagrantfile that couldn't be evaluated.
func (s *session) loadFailure(proj *project, err error) error {
	var ve *vagrantfile.Error
	if !errors.As(err, &ve) {
		return failf("The Vagrantfile %s couldn't be evaluated: %v", s.display(proj.File), err)
	}
	var b strings.Builder
	switch ve.Kind {
	case "syntax":
		b.WriteString("The Vagrantfile has a syntax error:\n  ")
	case "require_version":
		b.WriteString("The Vagrantfile asks for a version that this program doesn't claim to be:\n  ")
	case "exit":
		b.WriteString("The Vagrantfile stopped the program:\n  ")
	case "loader":
		b.WriteString("The Vagrantfile reader failed (this is a bug):\n  ")
	case "builtin":
		b.WriteString("The Vagrantfile can't be read by the built-in Ruby:\n  ")
	default:
		b.WriteString("The Vagrantfile raised an error:\n  ")
	}
	b.WriteString(s.problemLine(vagrantfile.Problem{File: ve.File, Line: ve.Line, Message: ve.Message + classSuffix(ve)}))
	for _, f := range ve.Backtrace {
		b.WriteString("\n    from " + f)
	}
	return failf("%s", b.String())
}

func classSuffix(e *vagrantfile.Error) string {
	if e.Kind == "exception" && e.Class != "" {
		return " (" + e.Class + ")"
	}
	return ""
}
