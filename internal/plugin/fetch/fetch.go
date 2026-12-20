// Package fetch is the daemon's own download of a plugin package (.agents/docs/design/third-party-plugins.md, "Install sources, integrity and
// authenticity"). The daemon connects from the host's network, so an address that comes from a person's request (or, later, a project's file) is a way
// to probe that network: the rules here are strict and have no setting that loosens them.
//
//   - Only https, with the certificate verified, and only an address that the configuration's patterns list (`plugins.third_party.url_allow`).
//   - At most three redirects, each one to an address the patterns list as well, over https.
//   - The connection goes through the egress feature's dialer, which looks the name up once, drops every answer that is never reachable (loopback,
//     private, link-local, multicast, reserved, and every address of this computer and its networks), and checks the address of the connection again at the
//     moment of connecting: an answer that changes between the look-up and the connection (DNS rebinding) is not followed, and nothing is connected to by a
//     second look-up.
//   - No proxy, no cookies, no credentials, no compression; the answer is 200 or an error; a size limit and a time limit cover the whole transfer.
//
// The body is handed on as it arrives. What is done with it (hashing it against the digest the person gave, before anything is stored) is the caller's.
package fetch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/dest"
	"github.com/moriyoshi/wei/internal/plugin/urlpattern"
)

// Defaults.
const (
	// DefaultTimeout is how long the whole transfer may take.
	DefaultTimeout = 60 * time.Second
	// MaxRedirects is how many redirects are followed.
	MaxRedirects = 3
)

// Error is a fetch that is refused or failed: the code the API answers with, the field at fault, and a sentence for a person.
type Error struct {
	Code    string
	Pointer string
	Reason  string
	Status  int
}

func (e *Error) Error() string { return e.Reason }

func refused(code, pointer, format string, a ...any) *Error {
	return &Error{Code: code, Pointer: pointer, Reason: fmt.Sprintf(format, a...), Status: 403}
}

func failed(format string, a ...any) *Error {
	return &Error{Code: api.CodeFetchFailed, Pointer: "/url", Reason: fmt.Sprintf(format, a...), Status: 502}
}

// Fetcher downloads packages.
type Fetcher struct {
	// Dialer makes every connection (and refuses the addresses that are never reachable). Required.
	Dialer *egress.Dialer
	// Roots are the certificate authorities a server is verified against; nil is the system's. Only the end-to-end build of the daemon sets it.
	Roots *x509.CertPool
	// RootsFunc, when set, is asked at each fetch instead (the end-to-end build's roots are the scenario's origins', which come and go while the daemon runs).
	RootsFunc func() *x509.CertPool
	// Timeout bounds the whole transfer (default 60 s).
	Timeout time.Duration
}

// New is a fetcher over the daemon's rules: the refusal check of the egress feature (the addresses of this computer, read from its interfaces, and the
// static table), and, in the build for end-to-end tests only, the seam that maps a public-looking name to a listener of the test.
func New(extraOwn func() []netip.Prefix) *Fetcher {
	return &Fetcher{Dialer: egress.NewFetchDialer(extraOwn), RootsFunc: egress.SeamRoots}
}

// Open fetches the address and returns the body, which is at most max bytes (an answer that says it is longer is refused at once, and one that turns out
// longer fails as it is read: `bundle_invalid`). Closing it ends the transfer. The address must match allow, and so must every redirect.
func (f *Fetcher) Open(ctx context.Context, raw string, allow urlpattern.Set, max int64) (io.ReadCloser, error) {
	if why := api.CheckPackageURL(raw); why != "" {
		return nil, &Error{Code: api.CodeBundleInvalid, Pointer: "/url", Reason: "the address " + why, Status: 400}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, &Error{Code: api.CodeBundleInvalid, Pointer: "/url", Reason: "the address is not a URL", Status: 400}
	}
	if len(allow) == 0 {
		return nil, refused(api.CodeSourceRefused, "/url", "the daemon fetches no address: plugins.third_party.url_allow lists none")
	}
	if !allow.Match(u) {
		return nil, refused(api.CodeSourceRefused, "/url", "%s is not an address that plugins.third_party.url_allow lists", hostOf(u))
	}
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	tr := &http.Transport{
		Proxy:                  nil,
		DisableCompression:     true,
		DisableKeepAlives:      true,
		DialContext:            f.dial,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: f.roots()},
		TLSHandshakeTimeout:    15 * time.Second,
		ResponseHeaderTimeout:  30 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
	}
	client := &http.Client{
		Transport: tr,
		Jar:       nil,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return failed("the address redirects more than %d times", MaxRedirects)
			}
			if why := api.CheckPackageURL(req.URL.String()); why != "" {
				return refused(api.CodeSourceRefused, "/url", "the address redirects to %s, which %s", hostOf(req.URL), why)
			}
			if !allow.Match(req.URL) {
				return refused(api.CodeSourceRefused, "/url", "the address redirects to %s, which plugins.third_party.url_allow does not list", hostOf(req.URL))
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		cancel()
		return nil, failed("the request could not be made")
	}
	req.Header.Set("User-Agent", "wei")
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		e := f.explain(ctx, err, u)
		cancel()
		tr.CloseIdleConnections()
		return nil, e
	}
	fail := func(e *Error) (io.ReadCloser, error) {
		_ = resp.Body.Close()
		cancel()
		tr.CloseIdleConnections()
		return nil, e
	}
	switch {
	case resp.StatusCode != http.StatusOK:
		return fail(failed("%s answered %d", hostOf(u), resp.StatusCode))
	case resp.Header.Get("Content-Encoding") != "" && !strings.EqualFold(resp.Header.Get("Content-Encoding"), "identity"):
		return fail(failed("%s answered with a Content-Encoding, and a package is taken as it is", hostOf(u)))
	case max > 0 && resp.ContentLength > max:
		e := &Error{Code: api.CodeBundleInvalid, Pointer: "/url", Reason: fmt.Sprintf("the answer says it is %d bytes, more than the %d bytes a package may be", resp.ContentLength, max), Status: 413}
		return fail(e)
	}
	return &body{ReadCloser: resp.Body, cancel: func() { cancel(); tr.CloseIdleConnections() }, ctx: ctx, host: hostOf(u), timeout: timeout, max: max}, nil
}

// body is the answer's body: reading it fails with a clear error when the time is over, and closing it ends the transfer.
type body struct {
	io.ReadCloser
	cancel  func()
	ctx     context.Context
	host    string
	timeout time.Duration
	max     int64
	read    int64
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.read += int64(n); b.max > 0 && b.read > b.max {
		return n, &Error{Code: api.CodeBundleInvalid, Pointer: "/url", Reason: fmt.Sprintf("the answer is longer than the %d bytes a package may be", b.max), Status: 413}
	}
	if err != nil && err != io.EOF && b.ctx.Err() != nil {
		return n, failed("%s took longer than %s to send the package", b.host, b.timeout.Round(time.Second))
	}
	return n, err
}

func (b *body) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func hostOf(u *url.URL) string {
	h := u.Hostname()
	if len(h) > 80 {
		h = h[:80] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x21 || r > 0x7e {
			return '?'
		}
		return r
	}, h)
}

// dial is the transport's way to connect: through the egress dialer, which refuses an address that is never reachable and checks the address of the
// connection when it is made. A name is looked up once for the connection.
func (f *Fetcher) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, ps, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, refused(api.CodeAddressRefused, "/url", "the address has a host and port that are not understood")
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		return nil, refused(api.CodeAddressRefused, "/url", "the address has a port that is not a number")
	}
	t, err := dest.ParseTarget(host, port)
	if err != nil {
		return nil, refused(api.CodeAddressRefused, "/url", "the host %s is not one the daemon connects to: %v", hostOf(&url.URL{Host: host}), err)
	}
	c, _, err := f.Dialer.Dial(ctx, t)
	if err != nil {
		var de *egress.DialError
		if errors.As(err, &de) && de.Code == agentapi.EgressCodeRefused {
			return nil, refused(api.CodeAddressRefused, "/url", "the daemon does not connect to %s: %s", hostOf(&url.URL{Host: host}), de.Reason)
		}
		return nil, err
	}
	return c, nil
}

// explain turns what the HTTP client says into the answer.
func (f *Fetcher) explain(ctx context.Context, err error, u *url.URL) error {
	var fe *Error
	if errors.As(err, &fe) {
		return fe
	}
	var de *egress.DialError
	switch {
	case errors.As(err, &de) && de.Code == agentapi.EgressCodeRefused:
		return refused(api.CodeAddressRefused, "/url", "the daemon does not connect to %s: %s", hostOf(u), de.Reason)
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		return failed("%s did not answer in time", hostOf(u))
	case errors.Is(ctx.Err(), context.Canceled):
		return failed("the fetch was cancelled")
	}
	var ce *tls.CertificateVerificationError
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	switch {
	case errors.As(err, &ce), errors.As(err, &ua), errors.As(err, &hn), errors.As(err, &ci):
		return failed("%s has a certificate that can't be verified", hostOf(u))
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return failed("%s did not answer in time", hostOf(u))
	}
	return failed("%s could not be fetched (%s)", hostOf(u), shorten(err))
}

func shorten(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && i+2 < len(s) {
		s = s[i+2:]
	}
	if len(s) > 100 {
		s = s[:100] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '?'
		}
		return r
	}, s)
}

func (f *Fetcher) roots() *x509.CertPool {
	if f.RootsFunc != nil {
		return f.RootsFunc()
	}
	return f.Roots
}
