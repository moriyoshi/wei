package mcpscript_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/mcpscript"
)

// docShell is the machine the examples of docs/mcp-scripts.md talk to: a prompt, an
// echo of what is typed (as a PTY does), and a few commands.
func docShell(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
	io.WriteString(rw, "vagrant@web:~$ ")
	br := bufio.NewReader(rw)
	confirming := false
	for {
		line, err := br.ReadString('\r')
		if err != nil {
			return 0
		}
		line = strings.TrimRight(line, "\r")
		io.WriteString(rw, line+"\r\n")
		cmd := strings.TrimSpace(line)
		switch {
		case confirming:
			confirming = false
			if strings.EqualFold(cmd, "y") || cmd == "" {
				io.WriteString(rw, "Setting up htop (3.4.1) ...\r\n")
			} else {
				io.WriteString(rw, "Abort.\r\n")
			}
		case cmd == "uname -r":
			io.WriteString(rw, "6.1.0-test\r\n")
		case strings.HasPrefix(cmd, "echo "):
			io.WriteString(rw, strings.TrimPrefix(cmd, "echo ")+"\r\n")
		case cmd == "whoami":
			io.WriteString(rw, "vagrant\r\n")
		case cmd == "make test":
			io.WriteString(rw, "Running 12 tests\r\n..........FF\r\n2 failures\r\n")
		case cmd == "make build":
			io.WriteString(rw, "building\r\ndone\r\n")
		case strings.HasPrefix(cmd, "sudo apt-get install"):
			io.WriteString(rw, "The following NEW packages will be installed: htop\r\nDo you want to continue? [Y/n] ")
			confirming = true
			continue
		case cmd == "sleep 1000":
			// runs until Ctrl-C
			for {
				b, err := br.ReadByte()
				if err != nil {
					return 0
				}
				if b == 3 {
					io.WriteString(rw, "^C\r\n")
					break
				}
			}
		case strings.HasPrefix(cmd, "exit"):
			return 0
		case cmd == "":
		default:
			io.WriteString(rw, "bash: "+strings.Fields(cmd)[0]+": command not found\r\n")
		}
		io.WriteString(rw, "vagrant@web:~$ ")
	}
}

// The examples in docs/mcp-scripts.md are run: each ```ruby block of the scripts
// section runs against docShell and must finish, and a block marked
// "ruby fails" must fail (it shows an error message). A block's comments of
// the form "# => text" are checked against what the script printed or
// returned, in order.
func TestTheExamplesInTheDocsRun(t *testing.T) {
	text, err := os.ReadFile("../../docs/mcp-scripts.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(text), "\n## Scripts: terminal_script\n")
	if !ok {
		t.Fatal("docs/mcp-scripts.md has no scripts section")
	}
	if i := strings.Index(section, "\n## "); i >= 0 {
		section = section[:i]
	}
	blocks := regexp.MustCompile("(?s)```ruby( fails)?\n(.*?)```").FindAllStringSubmatch(section, -1)
	if len(blocks) < 5 {
		t.Fatalf("only %d examples", len(blocks))
	}
	m := newManager(t)
	for i, b := range blocks {
		src, fails := b[2], b[1] != ""
		t.Run(strings.Split(src, "\n")[0], func(t *testing.T) {
			x := newTerm(t, docShell)
			res := x.run(t, m, src)
			if fails {
				if res.Status != mcpscript.Failed || res.Line == 0 {
					t.Fatalf("example %d should fail with a line: %+v", i, res)
				}
				return
			}
			if res.Status != mcpscript.Finished {
				t.Fatalf("example %d: %+v\n%s", i, res, src)
			}
			got := res.Output + "\n" + res.Value
			for _, want := range regexp.MustCompile(`(?m)# => (.+)$`).FindAllStringSubmatch(src, -1) {
				if !strings.Contains(got, want[1]) {
					t.Errorf("example %d: expected %q in\n%s", i, want[1], got)
				}
			}
		})
	}
}
