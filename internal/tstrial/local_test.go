package tstrial

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/engine"
)

// An exec whose client keeps its input open must still report the status.
func TestExecWithOpenStdin(t *testing.T) {
	l := &Local{Env: "e", Machine: "m", User: "u", Home: t.TempDir()}
	pr, pw := io.Pipe()
	defer pw.Close()
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() {
		code, err := l.Exec(context.Background(), "e", "m", engine.ExecRequest{Command: "echo hi; exit 3"}, engine.ExecStreams{Stdin: pr, Stdout: &out, Stderr: io.Discard})
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	select {
	case code := <-done:
		if code != 3 || out.String() != "hi\n" {
			t.Fatalf("code=%d out=%q", code, out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Exec did not return while its input was open")
	}
}
