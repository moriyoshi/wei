package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A command line stand-in that behaves like the real one where the builtins
// care: output on both streams, a status, and a Ctrl-C handler.
const fakeCLI = `#!/bin/bash
case "$1" in
  say)   echo "to-stdout"; echo "to-stderr" >&2 ;;
  fail)  printf 'first line\nsecond line\n' >&2; exit 3 ;;
  wait)  trap 'echo got-interrupt; exit 130' INT; echo started; while true; do sleep 0.1; done ;;
  stubborn) trap '' TERM HUP INT; echo started; while true; do sleep 0.1; done ;;
  tty)   if [ -t 0 ]; then echo on-a-terminal; else echo not-a-terminal; fi; read line; echo "typed: $line"; exit 4 ;;
esac
`

func cliConfig(t *testing.T, tgt *inproc) *Config {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fakecli")
	if err := os.WriteFile(bin, []byte(fakeCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t, tgt)
	cfg.CLI = bin
	return cfg
}

// A failing cli() shows the command's output as lines, not as a quoted string
// with \n in it.
func TestCLIFailureShowsItsOutputAsText(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "clifail", `
cli("fail")
`)
	res := runScenario(t, tgt, cliConfig(t, tgt), sc)
	if res.Status != Fail {
		t.Fatalf("%s", res.Status)
	}
	if !strings.Contains(res.Detail, "first line\nsecond line") || strings.Contains(res.Detail, `\n`) {
		t.Errorf("the output is not shown as text:\n%s", res.Detail)
	}
}

func TestCLIStdoutToKeepsStdoutOutOfTheResult(t *testing.T) {
	tgt := newInproc(t)
	out := filepath.Join(t.TempDir(), "stdout.txt")
	sc := scenarioFile(t, "clistdout", `
r = cli("say", stdout_to = "`+out+`")
assert_contains(r["output"], "to-stderr")
assert_not_contains(r["output"], "to-stdout")
assert_eq(read_file("`+out+`").strip(), "to-stdout")
`)
	if res := runScenario(t, tgt, cliConfig(t, tgt), sc); res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
}

// cli_start, cli_output, cli_signal and cli_wait: found by running them on a
// real Incus, where the folder of a started command was read back wrongly.
func TestCLIStartOutputSignalWait(t *testing.T) {
	tgt := newInproc(t)
	sc := scenarioFile(t, "clistart", `
h = cli_start("wait")
retry(lambda: assert_contains(cli_output(h), "started"), timeout = 20, every = 0.1)
cli_signal(h, "INT")
r = cli_wait(h, timeout = 20, check = False)
assert_eq(r["code"], 130, "the status of the command: " + r["output"])
assert_contains(r["output"], "got-interrupt")
assert_contains(r["output"], "started")

ok = cli_start("say")
r = cli_wait(ok)
assert_eq(r["code"], 0)
assert_contains(r["output"], "to-stdout")
assert_contains(r["output"], "to-stderr")

bad = cli_start("fail")
r = cli_wait(bad, check = False)
assert_eq(r["code"], 3)
assert_contains(r["output"], "first line\nsecond line")
cli_wait(cli_start("fail"), expect_fail = "exit status 3")
`)
	if res := runScenario(t, tgt, cliConfig(t, tgt), sc); res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
}

func TestCLIStartOnATerminal(t *testing.T) {
	if _, err := os.Stat("/usr/bin/script"); err != nil {
		if _, err := os.Stat("/bin/script"); err != nil {
			t.Skip("no script(1) here")
		}
	}
	tgt := newInproc(t)
	sc := scenarioFile(t, "clitty", `
h = cli_start("tty", tty = True, stdin = "hello\n")
r = cli_wait(h, timeout = 30, check = False)
assert_eq(r["code"], 4, r["output"])
assert_contains(r["output"], "on-a-terminal")
assert_contains(r["output"], "typed: hello")
h = cli_start("tty")
assert_contains(cli_wait(h, check = False)["output"], "not-a-terminal")
`)
	if res := runScenario(t, tgt, cliConfig(t, tgt), sc); res.Status != Pass {
		t.Fatalf("%s: %s\n%s", res.Status, res.Reason, res.Detail)
	}
}

// processesRunning lists the processes whose command line mentions marker.
func processesRunning(t *testing.T, marker string) []string {
	t.Helper()
	ents, _ := os.ReadDir("/proc")
	var out []string
	self := os.Getpid()
	for _, e := range ents {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "%d", &pid); err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil || !strings.Contains(string(b), marker) {
			continue
		}
		if st, _ := os.ReadFile("/proc/" + e.Name() + "/stat"); strings.Contains(string(st), ") Z ") {
			continue // dead, waiting to be reaped
		}
		out = append(out, e.Name()+" "+strings.ReplaceAll(string(b), "\x00", " "))
	}
	return out
}

// Whatever ends a scenario, the commands that cli_start started end with it:
// a failing assertion, a command that ignores TERM, one on a terminal. A
// failed run once left them running for hours.
func TestCLIStartedCommandsEndWithTheScenario(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"a failure before cli_wait", `
h = cli_start("wait")
retry(lambda: assert_contains(cli_output(h), "started"), timeout = 20, every = 0.1)
fail("the scenario fails with the command still running")
`},
		{"not waited for at all", `
cli_start("wait")
cli_start("wait")
`},
		{"a command that ignores TERM", `
h = cli_start("stubborn")
retry(lambda: assert_contains(cli_output(h), "started"), timeout = 20, every = 0.1)
`},
		{"a failure right after starting", `
cli_start("wait")
assert_eq(1, 2)
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgt := newInproc(t)
			cfg := cliConfig(t, tgt)
			sc := scenarioFile(t, "cliends", tc.script)
			runScenario(t, tgt, cfg, sc)
			if left := processesRunning(t, cfg.CLI); len(left) > 0 {
				for _, l := range left {
					if pid := strings.Fields(l)[0]; pid != "" {
						_ = exec.Command("kill", "-KILL", pid).Run()
					}
				}
				t.Fatalf("still running after the scenario:\n%s", strings.Join(left, "\n"))
			}
			if left, _ := filepath.Glob("/tmp/incus-e2e-cli.*"); len(left) > 0 {
				t.Errorf("folders left: %v", left)
			}
		})
	}
}
