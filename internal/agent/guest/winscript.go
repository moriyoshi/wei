package guest

// How the Windows agent turns a script job into files and a command line.
// Like winpath.go it has no build tag, so Linux tests cover it.

import (
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// utf8BOM makes Windows PowerShell 5.1 read a script as UTF-8; without it the
// file is read in the system's ANSI code page.
const utf8BOM = "\xef\xbb\xbf"

// psPrelude runs before the script, in the wrapper that starts it: output goes
// out as UTF-8, whatever the console's code page is.
const psPrelude = "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\r\n" +
	"$OutputEncoding = [Console]::OutputEncoding\r\n"

// winInterpreter returns the interpreter of a job: its Interpreter field, or
// PowerShell.
func winInterpreter(spec *api.JobSpec) string {
	if spec.Interpreter == "" {
		return api.InterpreterPowerShell
	}
	return spec.Interpreter
}

// winScriptFiles returns the files of a script job, by name: for PowerShell
// the script and a wrapper that starts it (and the exit status the wrapper
// gives), for cmd the batch file.
//
// Line endings are made CRLF: a batch file with bare LF breaks labels and
// goto, and PowerShell is indifferent.
func winScriptFiles(spec *api.JobSpec) (map[string][]byte, error) {
	script := crlf(spec.Script)
	switch winInterpreter(spec) {
	case api.InterpreterPowerShell:
		wrapper := utf8BOM + psPrelude +
			"& $args[0] @($args | Select-Object -Skip 1)\r\n" +
			"if ($null -ne $LASTEXITCODE) { exit $LASTEXITCODE }\r\n" +
			"exit 0\r\n"
		return map[string][]byte{
			"script.ps1": []byte(utf8BOM + script),
			"run.ps1":    []byte(wrapper),
		}, nil
	case api.InterpreterCmd:
		// No BOM: cmd would read it as part of the first command.
		return map[string][]byte{"script.bat": []byte("@chcp 65001 >nul\r\n" + script)}, nil
	}
	return nil, fmt.Errorf("interpreter: unknown interpreter %q", spec.Interpreter)
}

func crlf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// winScriptCmdLine returns the command line that runs a script job whose files
// are in dir, with System32 at sys32.
func winScriptCmdLine(spec *api.JobSpec, sys32, dir string) (string, error) {
	switch winInterpreter(spec) {
	case api.InterpreterPowerShell:
		argv := []string{
			sys32 + `\WindowsPowerShell\v1.0\powershell.exe`,
			"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-File", dir + `\run.ps1`, dir + `\script.ps1`,
		}
		return composeCmdLine(append(argv, spec.Args...)), nil
	case api.InterpreterCmd:
		var b strings.Builder
		b.WriteString(`"` + dir + `\script.bat"`)
		for _, a := range spec.Args {
			q, err := cmdArg(a)
			if err != nil {
				return "", err
			}
			b.WriteString(" " + q)
		}
		// /s keeps the outer quotes from being interpreted: cmd removes the
		// first and last one and runs what is left.
		return `"` + sys32 + `\cmd.exe" /d /s /c "` + b.String() + `"`, nil
	}
	return "", fmt.Errorf("interpreter: unknown interpreter %q", spec.Interpreter)
}

// cmdArg quotes one argument for a batch file. cmd has no way to escape a
// double quote or to stop %VAR% from being expanded on a command line, so an
// argument with either is refused rather than passed on changed.
func cmdArg(a string) (string, error) {
	if strings.ContainsAny(a, "\"%\r\n") {
		return "", fmt.Errorf("args: %q has a double quote, a percent sign or a line break, which cmd cannot take without changing them; use the PowerShell interpreter", truncate(a, 40))
	}
	if a == "" || strings.ContainsAny(a, " \t&|<>^()!,;=") {
		return `"` + a + `"`, nil
	}
	return a, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// composeCmdLine joins arguments by the rules every Windows program's C runtime
// (and Go's) uses to split them again: backslashes are literal except before a
// double quote.
func composeCmdLine(args []string) string {
	var b strings.Builder
	for i, a := range args {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(escapeArg(a))
	}
	return b.String()
}

func escapeArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"\n\v") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			for ; slashes > 0; slashes-- {
				b.WriteString(`\\`)
			}
			b.WriteString(`\"`)
			slashes = 0
		default:
			for ; slashes > 0; slashes-- {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
	}
	for ; slashes > 0; slashes-- {
		b.WriteString(`\\`)
	}
	b.WriteByte('"')
	return b.String()
}

// mergeEnv overlays env on base the way Windows sees names: without regard to
// case, the later spelling replacing the earlier one and keeping its place.
func mergeEnv(base []string, over map[string]string) []string {
	idx := map[string]int{}
	out := make([]string, 0, len(base)+len(over))
	for _, kv := range base {
		// A name may start with '=' (the per-drive directories "=C:").
		eq := strings.IndexByte(kv[min(1, len(kv)):], '=')
		if eq < 0 {
			continue
		}
		k := kv[:eq+min(1, len(kv))]
		idx[strings.ToUpper(k)] = len(out)
		out = append(out, kv)
	}
	for k, v := range over {
		u := strings.ToUpper(k)
		if i, ok := idx[u]; ok {
			out[i] = k + "=" + v
			continue
		}
		idx[u] = len(out)
		out = append(out, k+"="+v)
	}
	return out
}
