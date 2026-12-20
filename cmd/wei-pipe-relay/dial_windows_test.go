//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// These tests run only on Windows (GOOS=windows go test -c; from WSL the .exe runs through interop). They use pipes of their
// own, never the Windows agent's.

func testPipeName(t *testing.T) string {
	return fmt.Sprintf(`\\.\pipe\wei-pipe-relay-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
}

func TestMissingPipeFailsAtOnceAndSaysWhy(t *testing.T) {
	var out, errw safeBuffer
	start := time.Now()
	code := run([]string{testPipeName(t)}, strings.NewReader(""), &out, &errw)
	if code != 1 {
		t.Fatalf("code %d", code)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %v: a missing pipe must fail at once", time.Since(start))
	}
	for _, want := range []string{"is not running", "OpenSSH Authentication Agent", "ssh-add"} {
		if !strings.Contains(errw.String(), want) {
			t.Fatalf("the message lacks %q: %s", want, errw.String())
		}
	}
	if out.String() != "" {
		t.Fatalf("output on a failure: %q", out.String())
	}
}

func TestRelaysToARealNamedPipe(t *testing.T) {
	name := testPipeName(t)
	l, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() { // an agent that answers each 4-byte request with its reverse
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 4)
		for {
			if _, err := io.ReadFull(c, buf); err != nil {
				return
			}
			rev := []byte{buf[3], buf[2], buf[1], buf[0]}
			if _, err := c.Write(rev); err != nil {
				return
			}
		}
	}()
	inR, inW := io.Pipe()
	var out, errw safeBuffer
	done := make(chan int, 1)
	go func() { done <- run([]string{name}, inR, &out, &errw) }()
	for _, req := range []string{"abcd", "wxyz"} {
		before := len(out.String())
		if _, err := inW.Write([]byte(req)); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for len(out.String()) < before+4 {
			if time.Now().After(deadline) {
				t.Fatalf("no answer to %q: %q %q", req, out.String(), errw.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if out.String() != "dcbazyxw" {
		t.Fatalf("got %q", out.String())
	}
	inW.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("code %d: %s", code, errw.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not end with its input")
	}
}

func TestCheck(t *testing.T) {
	name := testPipeName(t)
	l, err := winio.ListenPipe(name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if c, err := l.Accept(); err == nil {
			c.Close()
		}
	}()
	var out, errw safeBuffer
	if code := run([]string{"--check", name}, strings.NewReader(""), &out, &errw); code != 0 || !strings.HasPrefix(out.String(), "ok:") {
		t.Fatalf("%d %q %q", code, out.String(), errw.String())
	}
}
