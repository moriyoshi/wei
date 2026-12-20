package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func shRun(t *testing.T, cmd string, stdin []byte) (stdout, stderr string, code int) {
	t.Helper()
	c := exec.Command("/bin/sh", "-c", cmd)
	var o, e bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = bytes.NewReader(stdin), &o, &e
	err := c.Run()
	if x, ok := err.(*exec.ExitError); ok {
		code = x.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return o.String(), e.String(), code
}

// A machine without an sftp-server says so in words and ends with the shell's "not found" status.
func TestSFTPCommandWithoutAServer(t *testing.T) {
	d := t.TempDir()
	_, errOut, code := shRun(t, sftpCommand([]string{filepath.Join(d, "a"), filepath.Join(d, "b")}), nil)
	if code != 127 || !strings.Contains(errOut, "no sftp-server") || !strings.Contains(errOut, "apt install openssh-sftp-server") {
		t.Fatalf("%d %q", code, errOut)
	}
}

// The first executable of the list runs, in place of the shell, and what goes through is not changed (a stand-in
// for the server that copies its input: binary data with zeros and line ends comes out as it went in).
func TestSFTPCommandRunsTheFirstServerAndPassesBinary(t *testing.T) {
	d := t.TempDir()
	notExec := filepath.Join(d, "first")
	if err := os.WriteFile(notExec, []byte("#!/bin/sh\necho wrong\n"), 0o644); err != nil { // not executable: skipped
		t.Fatal(err)
	}
	second := filepath.Join(d, "second")
	if err := os.WriteFile(second, []byte("#!/bin/sh\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 70000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	out, errOut, code := shRun(t, sftpCommand([]string{filepath.Join(d, "missing"), notExec, second}), data)
	if code != 0 || errOut != "" || out != string(data) {
		t.Fatalf("%d %q (%d bytes out)", code, errOut, len(out))
	}
}

// The paths are the ones distributions use, and the command carries nothing but them.
func TestSFTPCommandIsFixedText(t *testing.T) {
	for _, p := range []string{"/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server", "/usr/lib/ssh/sftp-server", "/usr/libexec/sftp-server"} {
		if !strings.Contains(SFTPCommand, p) {
			t.Errorf("%s is not in the list", p)
		}
	}
	if strings.Count(SFTPCommand, "'")%2 != 0 {
		t.Fatal("unbalanced quotes: " + SFTPCommand)
	}
}
