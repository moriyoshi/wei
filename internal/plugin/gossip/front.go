package gossip

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cgi"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

// The front is what a machine's Git talks to. A machine's connection arrives as a stream the daemon carried: first one JSON line from the daemon that
// says who is calling (the machine whose session carried it, never what the guest wrote), then the bytes of TLS. The front reads the line before it
// reads anything else, does the TLS handshake with its certificate for `gossip.<zone>`, and serves Git's smart HTTP protocol with `git http-backend`:
//
//	/me.git/...   the caller's own namespace: fetch and push (GIT_NAMESPACE=m-<machine>, http.receivepack on)
//	/all.git/...  every namespace: fetch only (http.receivepack off, and the front refuses git-receive-pack before Git is asked)
//
// The front never asks who is calling by anything the guest sent: it ignores Authorization, cookies and every Wei-* header (it passes Git only the few
// request headers it names), and it never answers 401. The paths it serves are three, and nothing else (no dumb protocol, no `..`).

// ReadLimit is how long the daemon's first line may be.
const preambleMax = 1024

// ParsePreamble reads the daemon's first line strictly: one JSON object with the fields the daemon writes, a machine caller that has a name a namespace can
// be made of, and the endpoint `git`. env, when set, is the environment the plugin runs for.
func ParsePreamble(line []byte, env string) (plugin.Preamble, error) {
	var p plugin.Preamble
	if len(line) == 0 || len(line) > preambleMax {
		return p, errors.New("the first line is empty or too long")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return plugin.Preamble{}, fmt.Errorf("the first line is not the daemon's: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return plugin.Preamble{}, errors.New("the first line has more than one value")
	}
	switch {
	case p.Caller != api.PluginCallerMachine:
		return plugin.Preamble{}, fmt.Errorf("the caller is %q: only a machine uses the repository", clip(p.Caller))
	case !ValidMachine(p.Machine):
		return plugin.Preamble{}, fmt.Errorf("%q is not the name of a machine", clip(p.Machine))
	case p.Endpoint != "git":
		return plugin.Preamble{}, fmt.Errorf("the endpoint is %q, not git", clip(p.Endpoint))
	case env != "" && p.Environment != env:
		return plugin.Preamble{}, fmt.Errorf("the call is for the environment %q, and this plugin serves %q", clip(p.Environment), clip(env))
	}
	return p, nil
}

// readLine reads the daemon's line from the raw connection: one byte at a time, so that nothing of the TLS that follows is taken with it.
func readLine(c net.Conn, max int) ([]byte, error) {
	var line []byte
	one := make([]byte, 1)
	for len(line) <= max {
		if _, err := io.ReadFull(c, one); err != nil {
			return nil, err
		}
		if one[0] == '\n' {
			return line, nil
		}
		line = append(line, one[0])
	}
	return nil, errors.New("the first line is too long")
}

// Front serves the repositories on the stream endpoint's listener.
type Front struct {
	Repo *Repo
	Leaf *Leaf
	// Env is the environment the plugin runs for ("" accepts any, which only tests do).
	Env string
	Log *log.Logger
	// CgiPath is `git` (http-backend is its subcommand).
	CgiPath string
	// OnPush, when set, is called after a push was served (the export is brought up to date).
	OnPush func()

	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func (f *Front) logf(format string, a ...any) {
	if f.Log != nil {
		f.Log.Printf(format, a...)
	}
}

// Serve accepts connections until ctx ends.
func (f *Front) Serve(ctx context.Context, ln net.Listener) {
	f.mu.Lock()
	f.conns = map[net.Conn]struct{}{}
	f.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
		f.mu.Lock()
		for c := range f.conns {
			_ = c.Close()
		}
		f.mu.Unlock()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns[c] = struct{}{}
		f.mu.Unlock()
		go func() {
			defer func() {
				_ = c.Close()
				f.mu.Lock()
				delete(f.conns, c)
				f.mu.Unlock()
			}()
			f.handle(ctx, c)
		}()
	}
}

// tlsConfig is the server's: TLS 1.2 or later, HTTP/1.1 only, the certificate as the manager has it now.
func (f *Front) tlsConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, GetCertificate: f.Leaf.GetCertificate}
}

func (f *Front) handle(ctx context.Context, c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := readLine(c, preambleMax)
	if err != nil {
		return
	}
	pre, err := ParsePreamble(line, f.Env)
	if err != nil {
		f.logf("a stream was refused: %v", err)
		return
	}
	tc := tls.Server(c, f.tlsConfig())
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = tc.HandshakeContext(hctx)
	cancel()
	if err != nil {
		f.logf("the TLS handshake with %s failed: %v", pre.Machine, err)
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	f.serveConn(ctx, tc, pre.Machine)
}

// oneConn is a listener that has one connection to give.
type oneConn struct {
	c      net.Conn
	given  bool
	closed chan struct{}
	once   sync.Once
}

func (o *oneConn) Accept() (net.Conn, error) {
	if !o.given {
		o.given = true
		return o.c, nil
	}
	<-o.closed
	return nil, net.ErrClosed
}
func (o *oneConn) Close() error   { o.once.Do(func() { close(o.closed) }); return nil }
func (o *oneConn) Addr() net.Addr { return o.c.LocalAddr() }

// maxConnLife bounds how long one connection may be served (the daemon's idle timeout ends one that carries nothing).
const maxConnLife = 30 * time.Minute

func (f *Front) serveConn(ctx context.Context, c net.Conn, machine string) {
	done := make(chan struct{})
	var once sync.Once
	srv := &http.Server{
		Handler:           f.handler(machine),
		ReadHeaderTimeout: 20 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnState: func(_ net.Conn, st http.ConnState) {
			if st == http.StateClosed || st == http.StateHijacked {
				once.Do(func() { close(done) })
			}
		},
	}
	ol := &oneConn{c: c, closed: make(chan struct{})}
	go func() { _ = srv.Serve(ol) }()
	timer := time.NewTimer(maxConnLife)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
	}
	_ = ol.Close()
	_ = srv.Close()
}

// route is what a path of the front means.
type route struct {
	repo    string // "me" or "all"
	service string // "git-upload-pack" or "git-receive-pack"
	refs    bool   // info/refs (the advertisement) and not the service's own request
}

// parsePath maps the request's path to a route, or says why there is none. Exactly three shapes are served, under the two repositories' names.
func parsePath(p, query, method string) (route, int, string) {
	var rt route
	switch {
	case strings.HasPrefix(p, api.GossipMeRepo+"/"):
		rt.repo, p = "me", strings.TrimPrefix(p, api.GossipMeRepo)
	case strings.HasPrefix(p, api.GossipAllRepo+"/"):
		rt.repo, p = "all", strings.TrimPrefix(p, api.GossipAllRepo)
	default:
		return rt, http.StatusNotFound, "no such repository: this is /me.git and /all.git"
	}
	switch p {
	case "/info/refs":
		if method != "GET" {
			return rt, http.StatusMethodNotAllowed, "info/refs is a GET"
		}
		q, err := url.ParseQuery(query)
		if err != nil || len(q) != 1 || len(q["service"]) != 1 {
			return rt, http.StatusForbidden, "only the smart protocol is served: info/refs?service=git-upload-pack or git-receive-pack (no dumb protocol)"
		}
		rt.service, rt.refs = q.Get("service"), true
	case "/git-upload-pack":
		if method != "POST" {
			return rt, http.StatusMethodNotAllowed, "git-upload-pack is a POST"
		}
		rt.service = "git-upload-pack"
	case "/git-receive-pack":
		if method != "POST" {
			return rt, http.StatusMethodNotAllowed, "git-receive-pack is a POST"
		}
		rt.service = "git-receive-pack"
	default:
		return rt, http.StatusNotFound, "no such path"
	}
	if rt.service != "git-upload-pack" && rt.service != "git-receive-pack" {
		return rt, http.StatusForbidden, "the service is git-upload-pack or git-receive-pack"
	}
	if rt.service == "git-receive-pack" && rt.repo != "me" {
		return rt, http.StatusForbidden, "pushes are taken at /me.git only: /all.git is for fetching"
	}
	return rt, 0, ""
}

func plainError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	fmt.Fprintln(w, msg)
}

// maxFetchBody bounds a fetch's request (the wants and haves).
const maxFetchBody = 8 << 20

func (f *Front) handler(machine string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt, code, why := parsePath(r.URL.Path, r.URL.RawQuery, r.Method)
		if code != 0 {
			plainError(w, code, why)
			return
		}
		env := Env{CGI: true}
		if rt.repo == "me" {
			env.Namespace, env.Receive = NamespaceOf(machine), true
		} else {
			// Every machine's refs, except the private notes: the ones to hide are looked for at each request, and a request that can't say what they are is not served.
			hides, err := f.Repo.PrivateHides(r.Context())
			if err != nil {
				f.logf("the private notes could not be listed: %v", err)
				plainError(w, http.StatusServiceUnavailable, "the repository is busy: try again")
				return
			}
			env.Hide = hides
		}
		body := r.Body
		contentLength := r.ContentLength
		hdr := http.Header{}
		hdr.Set("Accept", "*/*")
		if ct := r.Header.Get("Content-Type"); r.Method == "POST" {
			want := "application/x-" + rt.service + "-request"
			if ct != want {
				plainError(w, http.StatusUnsupportedMediaType, "the request's content type is "+want)
				return
			}
			hdr.Set("Content-Type", ct)
		}
		// Protocol version 2 is not offered: its fetch takes a request for any object by its id (`uploadpack.hideRefs` and `allowAnySHA1InWant` are of the older
		// protocol), which would let a machine that knows the id of a private notes commit have it. Versions 0 and 1 serve only the tips that are advertised.
		if v := r.Header.Get("Git-Protocol"); v == "version=0" || v == "version=1" {
			hdr.Set("Git-Protocol", v)
		}
		if ua := CleanText(r.Header.Get("User-Agent"), 100); ua != "" {
			hdr.Set("User-Agent", ua)
		}
		switch rt.service {
		case "git-receive-pack":
			if r.Method == "POST" {
				if r.Header.Get("Content-Encoding") != "" {
					plainError(w, http.StatusForbidden, "a push's request is not compressed (Content-Encoding)")
					return
				}
				body = http.MaxBytesReader(w, r.Body, api.MaxGossipPushBytes+1<<20)
				cmds, raw, err := ReadCommands(body)
				if err != nil {
					var pe *ErrPush
					if errors.As(err, &pe) {
						f.logf("a push of %s was refused: %s", machine, pe.Why)
						plainError(w, http.StatusForbidden, "refused: "+pe.Why)
						return
					}
					plainError(w, http.StatusBadRequest, "the push's request can't be read")
					return
				}
				_ = cmds
				body, contentLength = io.NopCloser(io.MultiReader(bytes.NewReader(raw), body)), -1
			}
		default:
			if r.Method == "POST" {
				if e := r.Header.Get("Content-Encoding"); e == "gzip" {
					hdr.Set("Content-Encoding", "gzip")
				} else if e != "" {
					plainError(w, http.StatusUnsupportedMediaType, "Content-Encoding is gzip or absent")
					return
				}
				body = http.MaxBytesReader(w, r.Body, maxFetchBody)
			}
		}
		q := url.Values{}
		if rt.refs {
			q.Set("service", rt.service)
		}
		r2 := &http.Request{Method: r.Method, URL: &url.URL{Path: "/repo.git" + strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, api.GossipMeRepo), api.GossipAllRepo), RawQuery: q.Encode()},
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: hdr, Body: body, ContentLength: contentLength, Host: "gossip", RemoteAddr: "127.0.0.1:0"}
		if r.Method == "GET" {
			r2.Body, r2.ContentLength = nil, 0
		}
		r2 = r2.WithContext(r.Context())
		h := &cgi.Handler{Path: f.gitPath(), Args: []string{"http-backend"}, Root: "", Dir: f.Repo.dir, Env: f.Repo.Environ(env), InheritEnv: []string{}, Logger: f.cgiLog(), Stderr: f.cgiStderr()}
		release, err := f.Repo.acquire(r.Context())
		if err != nil {
			plainError(w, http.StatusServiceUnavailable, "the repository is busy")
			return
		}
		defer release()
		h.ServeHTTP(w, r2)
		if rt.service == "git-receive-pack" && r.Method == "POST" && f.OnPush != nil {
			f.OnPush()
		}
	})
}

// gitPath is the program, found on the plugin's own PATH (net/http/cgi runs the path it is given and looks nowhere).
func (f *Front) gitPath() string {
	p := f.CgiPath
	if p == "" {
		p = f.Repo.git
	}
	if !strings.Contains(p, "/") {
		if q, err := exec.LookPath(p); err == nil {
			return q
		}
	}
	return p
}

// cgiLog and cgiStderr send what the CGI handler and Git say of themselves to the plugin's log (it may hold a guest's text: cut and cleaned).
func (f *Front) cgiLog() *log.Logger {
	if f.Log == nil {
		return log.New(io.Discard, "", 0)
	}
	return log.New(&cleanWriter{l: f.Log, prefix: "http-backend: "}, "", 0)
}

func (f *Front) cgiStderr() io.Writer {
	if f.Log == nil {
		return io.Discard
	}
	return &cleanWriter{l: f.Log, prefix: "git: "}
}

type cleanWriter struct {
	l      *log.Logger
	prefix string
}

func (c *cleanWriter) Write(p []byte) (int, error) {
	if s := CleanText(string(p), 300); s != "" {
		c.l.Print(c.prefix + s)
	}
	return len(p), nil
}
