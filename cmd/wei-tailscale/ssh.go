package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	gliderssh "github.com/tailscale/gliderssh"

	"github.com/moriyoshi/wei/internal/narrow"
)

// sftpServerPaths are the places that OpenSSH's file transfer server is installed in on the distributions that have
// one: Debian and Ubuntu, Fedora and Arch, Alpine and others, the BSDs.
var sftpServerPaths = []string{
	"/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server", "/usr/lib/ssh/sftp-server",
	"/usr/libexec/sftp-server", "/usr/lib/sftp-server",
}

// sftpCommand runs the guest's own sftp-server, from the first of paths that is an executable. It speaks SFTP on its
// standard input and output. A machine without one says so on the client's screen and exits with 127. The login shell
// of the signed-in user starts it, as it does for any command, so that shell may be anything: the snippet is given to
// /bin/sh. The text is fixed (the paths are ours): nothing the client sent reaches a shell.
func sftpCommand(paths []string) string {
	return `/bin/sh -c 'for p in ` + strings.Join(paths, " ") + `; do [ -x "$p" ] && exec "$p"; done; ` +
		`echo "SFTP is not available on this machine: it has no sftp-server (on Debian and Ubuntu: apt install openssh-sftp-server)" >&2; exit 127'`
}

// SFTPCommand is the command that a session with the sftp subsystem runs in the machine.
var SFTPCommand = sftpCommand(sftpServerPaths)

// signalNumbers are the names SSH clients send and Linux's numbers for them.
var signalNumbers = map[string]int{
	"HUP": 1, "INT": 2, "QUIT": 3, "ILL": 4, "ABRT": 6, "FPE": 8, "KILL": 9, "USR1": 10, "SEGV": 11,
	"USR2": 12, "PIPE": 13, "ALRM": 14, "TERM": 15,
}

// session turns an SSH session into one of the narrow socket, and says why in
// words when the daemon refuses: a session that is refused is a message on the
// client's screen and an exit status, not a hang.
func (n *node) session(ctx context.Context, s gliderssh.Session, peer string) {
	defer func() { _ = s.Close() }()
	start := time.Now()
	defer func() {
		n.s.o.Log.Info("ssh session ended", "node", n.name, "after", time.Since(start).Round(time.Millisecond).String(), "client_gone", s.Context().Err() != nil)
	}()
	n.mu.Lock()
	info := n.info
	n.mu.Unlock()
	say := func(msg string) {
		if _, _, pty := s.Pty(); pty {
			_, _ = io.WriteString(s, "wei: "+msg+"\r\n")
		} else {
			_, _ = io.WriteString(s.Stderr(), "wei: "+msg+"\n")
		}
		_ = s.Exit(1)
	}
	sub := s.Subsystem()
	if sub != "" && sub != "sftp" {
		say("the subsystem " + sub + " is not offered")
		return
	}
	pty, winCh, isPty := s.Pty()
	cmd := s.RawCommand()
	if sub == "sftp" {
		// scp and sftp: the machine's own sftp-server, as the signed-in user, over this session. The command is fixed
		// text of ours: nothing the client sent reaches a shell.
		isPty, cmd = false, SFTPCommand
	}
	if isPty && cmd != "" {
		say("a command with a terminal (ssh -t) is not offered; use a shell or a command without -t")
		return
	}
	req := narrow.SessionRequest{User: s.User(), Cmd: cmd, PTY: isPty}
	if isPty {
		req.Cols, req.Rows = max(pty.Window.Width, 1), max(pty.Window.Height, 1)
	}
	sess, err := n.s.client.OpenSession(ctx, info.Env, info.Machine, req)
	if err != nil {
		var re *narrow.RefusedError
		if errors.As(err, &re) {
			if sub == "sftp" {
				say("SFTP is not available on this machine: " + re.Message + " (Windows machines have no SFTP here)")
			} else {
				say(re.Message)
			}
		} else {
			say("the daemon can't be reached: " + err.Error())
		}
		n.s.o.Log.Info("ssh session refused", "node", n.name, "user", s.User(), "peer", peer, "reason", err.Error())
		return
	}
	defer sess.Close()
	n.s.o.Log.Info("ssh session", "node", n.name, "user", s.User(), "peer", peer, "pty", isPty, "cmd", cmd)

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A client that goes away without a word (killed, or its network gone) ends
	// the SSH context; the session of the daemon must end with it, or the
	// command would keep running with nobody to read it.
	go func() {
		select {
		case <-s.Context().Done():
			sess.Close()
		case <-sctx.Done():
		}
	}()
	go func() { // the client's window
		for {
			select {
			case w, ok := <-winCh:
				if !ok {
					return
				}
				_ = sess.Resize(w.Width, w.Height)
			case <-sctx.Done():
				return
			}
		}
	}()
	sigs := make(chan gliderssh.Signal, 8)
	s.Signals(sigs)
	go func() {
		for {
			select {
			case sg := <-sigs:
				if num, ok := signalNumbers[strings.TrimPrefix(string(sg), "SIG")]; ok {
					_ = sess.Signal(num)
				}
			case <-sctx.Done():
				return
			}
		}
	}()
	go func() { // the client's input
		buf := make([]byte, 16<<10)
		for {
			k, err := s.Read(buf)
			if k > 0 {
				if sess.Stdin(buf[:k]) != nil {
					return
				}
			}
			if err != nil {
				if !isPty {
					_ = sess.CloseStdin() // the end of the input, as the command sees it
				}
				return
			}
		}
	}()
	for {
		typ, p, err := sess.Recv()
		if err != nil {
			// No exit status came: the daemon ended the session (it stopped, or the
			// machine did). That must not look like the command's own success.
			if sctx.Err() == nil {
				say("the session was cut off before the command ended (the daemon or the machine stopped)")
			}
			return
		}
		switch typ {
		case narrow.FrameStdout:
			if _, err := s.Write(p); err != nil {
				return
			}
		case narrow.FrameStderr:
			if _, err := s.Stderr().Write(p); err != nil {
				return
			}
		case narrow.FrameExit:
			_ = s.Exit(narrow.ExitCode(p))
			return
		}
	}
}
