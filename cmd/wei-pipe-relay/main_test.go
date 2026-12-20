package main

import (
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestValidPipe(t *testing.T) {
	for _, ok := range []string{DefaultPipe, `\\.\pipe\x`} {
		if err := validPipe(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", `\\.\pipe\`, `\\server\pipe\openssh-ssh-agent`, `\\.\pipe\a\b`, `\\.\pipe\a/b`, `C:\Windows\x`, `/tmp/sock`, `\\.\pipe\..\x`} {
		if err := validPipe(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRunRefusesBadArguments(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{"a", "b"}, strings.NewReader(""), &out, &errw); code != 2 {
		t.Fatalf("code %d", code)
	}
	errw.Reset()
	if code := run([]string{`C:\x`}, strings.NewReader(""), &out, &errw); code != 2 || !strings.Contains(errw.String(), "not a local named pipe") {
		t.Fatalf("code %d, %q", code, errw.String())
	}
}

// The relay copies both ways, and the end of the input closes the pipe and is not an error.
func TestRelayCopiesBothWaysAndEndsWithTheInput(t *testing.T) {
	srv, cli := net.Pipe()
	go func() { // an echo server standing for the agent
		buf := make([]byte, 64)
		for {
			n, err := srv.Read(buf)
			if err != nil {
				return
			}
			if _, err := srv.Write(bytes.ToUpper(buf[:n])); err != nil {
				return
			}
		}
	}()
	inR, inW := io.Pipe()
	var out safeBuffer
	done := make(chan error, 1)
	go func() { done <- relay(cli, inR, &out) }()
	if _, err := inW.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for out.String() != "HELLO" {
		if time.Now().After(deadline) {
			t.Fatalf("got %q", out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not end with its input")
	}
}

// The agent hanging up ends the relay.
func TestRelayEndsWhenThePipeCloses(t *testing.T) {
	srv, cli := net.Pipe()
	inR, inW := io.Pipe()
	defer inW.Close()
	done := make(chan error, 1)
	go func() { done <- relay(cli, inR, io.Discard) }()
	srv.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay did not end when the pipe did")
	}
}
