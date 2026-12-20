package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Refusal is an answer of the daemon that is not the plugin's: the manifest does not allow the call, a limit stopped it, or the plugin is not
// there. The words are the daemon's own; a plugin or a guest never writes one.
type Refusal struct {
	Status  int
	Code    string
	Message string
	// Pointer names the field at fault (a JSON pointer into the request or the package), when there is one.
	Pointer string
}

func (r *Refusal) Error() string { return r.Message }

func refuse(status int, code, format string, args ...any) *Refusal {
	return &Refusal{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Caller says who is calling, as the daemon knows it: never from what the caller wrote.
type Caller struct {
	// Kind is api.PluginCallerMachine, PluginCallerPerson, PluginCallerDaemon or PluginCallerMCP.
	Kind string
	// Machine is the machine whose control session carried the call (Kind machine), or the machine whose AI agent made it (Kind mcp).
	Machine string
	// Person is how a person came: "web" or "socket" (Kind person).
	Person string
	// For a delivery of OpenTelemetry to a sink (Kind daemon, sink.go): the machine the bytes came from, where they came from (Wei-Log-Source), and the
	// headers that the sink's manifest fixes. All are the daemon's own: the machine is the one the daemon holds the connection of, and nothing of a
	// guest's request is among them.
	Source  string
	Headers map[string]string
	// RelayPort is the port the plugin's stream endpoint has in the machines now (a setting of the person may change it); the daemon fills it in for a
	// plugin whose endpoint has a port setting, and forward says it in Wei-Relay-Port. 0 when the plugin has no such endpoint.
	RelayPort int
}

// who is the key the limits of an endpoint count a caller by.
func (c Caller) who() string {
	switch c.Kind {
	case api.PluginCallerMachine:
		return "machine:" + c.Machine
	case api.PluginCallerMCP:
		return "mcp:" + c.Machine
	case api.PluginCallerPerson:
		return "person"
	}
	return c.Kind
}

// Limits of the parsing of a request; they are not the manifest's, they bound what the daemon reads before it knows which endpoint it is.
const (
	maxHeadBytes   = 32 << 10
	callTimeout    = 30 * time.Second
	headerTimeout  = 30 * time.Second
	maxRespHeaders = 64 << 10
)

// limitedReader stops after n bytes; the header of a request is read under it, and then the limit is lifted.
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("the request's header is too large")
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, err
}

// readRequest reads one request from a connection, its header within maxHeadBytes. The body is not read: its size is the endpoint's to bound.
func readRequest(r io.Reader) (*http.Request, *bufio.Reader, error) {
	lr := &limitedReader{r: r, n: maxHeadBytes}
	br := bufio.NewReaderSize(lr, 4096)
	req, err := http.ReadRequest(br)
	if err != nil {
		return nil, nil, err
	}
	lr.n = 1 << 62 // the body is bounded where its endpoint is known
	return req, br, nil
}

// hopByHop are the headers that are about one connection and are never forwarded.
var hopByHop = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Expect",
	"Host", "Content-Length"}

// notToPlugin are request headers that carry a credential or a session. The daemon never gives a plugin one: the call's authority is the
// daemon's (Wei-Caller and the manifest), and a plugin has no credential of its own to be given or to ask for. A caller that wrote one (a
// person's explicit header in a call through the API, a guest program's request) is not heard by the plugin.
var notToPlugin = []string{"Authorization", "Cookie", "Cookie2", "Accept-Encoding"}

// isWei says whether a header name is one that only the daemon sets.
func isWei(name string) bool { return strings.HasPrefix(strings.ToLower(name), "wei-") }

// maxHeaderValue bounds a response header's value that the daemon forwards.
const maxHeaderValue = 1024

// responseHeaders are the only headers of a plugin's answer that the daemon passes on, and how each is cleaned (a value that does not pass is
// dropped with its header). Everything else is dropped: a plugin must not be able to set a cookie, a redirect, a content-security policy, a
// cross-origin or transport-security rule, a header of the daemon's own (`Wei-*`, such as `Wei-Refused`) or any header that is not about its body.
// Content-Length and Connection are the daemon's (writeAnswer sets them from what it read); Content-Encoding is a refusal, not a drop (forward).
//
//	Content-Type, Content-Disposition, Cache-Control, Expires, Pragma, ETag, Last-Modified, Retry-After
var responseHeaders = map[string]func(string) (string, bool){
	"Content-Type":        cleanContentType,
	"Content-Disposition": cleanDisposition,
	"Cache-Control":       cleanValue,
	"Expires":             cleanValue,
	"Pragma":              cleanValue,
	"Etag":                cleanValue,
	"Last-Modified":       cleanValue,
	"Retry-After":         cleanValue,
}

// cleanValue accepts a short value of printable text (no control character, and no bytes outside ASCII).
func cleanValue(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > maxHeaderValue {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 && c != '\t' || c >= 0x7f {
			return "", false
		}
	}
	return v, true
}

func cleanContentType(v string) (string, bool) {
	v, ok := cleanValue(v)
	if !ok {
		return "", false
	}
	if _, _, err := mime.ParseMediaType(v); err != nil {
		return "", false
	}
	return v, true
}

// cleanDisposition keeps `attachment` or `inline` and a plain file name (no directory, no quote, no control character); the parameters other
// than filename are dropped.
func cleanDisposition(v string) (string, bool) {
	v, ok := cleanValue(v)
	if !ok {
		return "", false
	}
	typ, params, err := mime.ParseMediaType(v)
	if err != nil || typ != "attachment" && typ != "inline" {
		return "", false
	}
	var p map[string]string
	if name := plainFileName(params["filename"]); name != "" {
		p = map[string]string{"filename": name}
	}
	out := mime.FormatMediaType(typ, p)
	return out, out != ""
}

func plainFileName(s string) string {
	if i := strings.LastIndexAny(s, "/\\"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == ';' || r == '%' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "." || s == ".." || len(s) > 128 {
		return ""
	}
	return s
}

// allowedResponse is the part of a plugin's answer headers that the daemon forwards; drop is told the name of each header that was not (it may
// be nil). Only the first value of a header is kept.
func allowedResponse(in http.Header, drop func(name string)) http.Header {
	out := http.Header{}
	for k, vs := range in {
		clean, ok := responseHeaders[http.CanonicalHeaderKey(k)]
		if ok && len(vs) > 0 {
			var v string
			if v, ok = clean(vs[0]); ok {
				out.Set(k, v)
				continue
			}
		}
		// Date is every Go server's own, and the connection's headers are not a plugin's doing: neither is worth a line in the log.
		if drop != nil && !strings.EqualFold(k, "Date") && !slices.ContainsFunc(hopByHop, func(x string) bool { return strings.EqualFold(x, k) }) {
			drop(k)
		}
	}
	return out
}

// Match finds the http endpoint of eps that answers a method and a path, or says why none does (naming the endpoint, the method and the path:
// the manifest refuses, the plugin never sees the call).
func Match(eps []Endpoint, method, p string) (Endpoint, *Refusal) {
	if trim := strings.TrimSuffix(p, "/"); p == "" || p[0] != '/' || trim != "" && path.Clean(trim) != trim {
		return Endpoint{}, refuse(http.StatusForbidden, api.CodeEndpointRefused, "the path %q is not a clean path (no //, no . or .. segment)", clip(p))
	}
	var onPath []Endpoint
	for _, e := range eps {
		if e.Kind != api.PluginEndpointHTTP {
			continue
		}
		if pathMatches(e.Path, p) {
			if slices.Contains(e.Methods, method) {
				return e, nil
			}
			onPath = append(onPath, e)
		}
	}
	if len(onPath) > 0 {
		return Endpoint{}, refuse(http.StatusForbidden, api.CodeEndpointRefused, "the endpoint %s does not answer %s (%s)", onPath[0].Name, clip(method), strings.Join(onPath[0].Methods, ", "))
	}
	return Endpoint{}, refuse(http.StatusForbidden, api.CodeEndpointRefused, "no endpoint of the plugin answers %s %s", clip(method), clip(p))
}

func pathMatches(pattern, p string) bool {
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(p, pattern) || p+"/" == pattern
	}
	return p == pattern
}

func clip(s string) string {
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// gate bounds one caller's use of one endpoint: calls a minute (a token bucket) and calls at once.
type gate struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
	rate   float64 // a second
	burst  float64
	active int
	max    int
}

func newGate(rate, concurrent int, now time.Time) *gate {
	burst := float64(max(10, concurrent))
	if float64(rate)/60 > burst {
		burst = float64(rate) / 60
	}
	return &gate{tokens: burst, last: now, rate: float64(rate) / 60, burst: burst, max: concurrent}
}

// enter takes a place; the returned func gives it back.
func (g *gate) enter(now time.Time) (func(), *Refusal) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active >= g.max {
		return nil, refuse(http.StatusTooManyRequests, api.CodePluginLimit, "%d calls are running already (the endpoint's limit); try again", g.max)
	}
	g.tokens = min(g.burst, g.tokens+now.Sub(g.last).Seconds()*g.rate)
	g.last = now
	if g.tokens < 1 {
		return nil, refuse(http.StatusTooManyRequests, api.CodePluginLimit, "too many calls in a short time (the endpoint allows %d a minute)", int(g.rate*60))
	}
	g.tokens--
	g.active++
	return func() {
		g.mu.Lock()
		g.active--
		g.mu.Unlock()
	}, nil
}

// answer is what the plugin said, or the daemon's refusal.
type answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// forward sends one request to the plugin's http API and reads its answer, within the endpoint's limits. dial opens the connection to the plugin
// (the agent's loopback connection); a plugin that does not answer is plugin_down, with no hang: the call has a time limit.
// drop is told the name of each header of the plugin's answer that is not passed on (see responseHeaders); it may be nil.
func forward(ctx context.Context, dial func(ctx context.Context) (net.Conn, error), ep Endpoint, c Caller, env string, req *http.Request, body []byte, drop func(name string)) (*answer, *Refusal) {
	h := http.Header{}
	for k, vs := range req.Header {
		if isWei(k) || slices.ContainsFunc(hopByHop, func(x string) bool { return strings.EqualFold(x, k) }) ||
			slices.ContainsFunc(notToPlugin, func(x string) bool { return strings.EqualFold(x, k) }) {
			continue
		}
		h[k] = slices.Clone(vs)
	}
	h.Set("Wei-Caller", c.Kind)
	h.Set("Wei-Environment", env)
	if c.RelayPort > 0 {
		h.Set(HeaderRelayPort, strconv.Itoa(c.RelayPort))
	}
	switch c.Kind {
	case api.PluginCallerMachine, api.PluginCallerMCP:
		// An AI agent's call carries the machine it runs in, the daemon's word from the control session (introspect: the owner), as a machine's does.
		h.Set("Wei-Machine", c.Machine)
	case api.PluginCallerPerson:
		h.Set("Wei-Person", c.Person)
	case api.PluginCallerDaemon:
		if c.Machine != "" {
			h.Set("Wei-Machine", c.Machine)
		}
		if c.Source != "" {
			h.Set("Wei-Log-Source", c.Source)
		}
		for k, v := range c.Headers {
			h.Set(k, v) // the manifest's fixed headers: set last, after the caller's own were stripped (an Authorization the caller wrote is not heard)
		}
	}
	out := &http.Request{Method: req.Method, URL: &url.URL{Scheme: "http", Host: "plugin", Path: req.URL.Path, RawQuery: req.URL.RawQuery}, Header: h, Host: "plugin"}
	if len(body) > 0 || req.Method == "POST" || req.Method == "PUT" || req.Method == "PATCH" {
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
		out.GetBody = nil
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	out = out.WithContext(ctx)
	tr := &http.Transport{
		DialContext:            func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives:      true,
		DisableCompression:     true, // the plugin answers in the clear: the limits count the bytes the caller gets
		ResponseHeaderTimeout:  headerTimeout,
		MaxResponseHeaderBytes: maxRespHeaders,
		Proxy:                  nil,
	}
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(out)
	if err != nil {
		if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the call was given up")
		}
		return nil, refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the plugin did not answer: %s", oneLine(err.Error(), 160))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 599 {
		return nil, refuse(http.StatusBadGateway, api.CodePluginBadAnswer, "the plugin answered with the status %d, which the daemon does not pass on", resp.StatusCode)
	}
	if e := strings.TrimSpace(resp.Header.Get("Content-Encoding")); e != "" && !strings.EqualFold(e, "identity") {
		return nil, refuse(http.StatusBadGateway, api.CodePluginBadAnswer, "the plugin's answer has a Content-Encoding (%s), which the daemon does not pass on: it asked for none", oneLine(e, 40))
	}
	lim := ep.MaxResponse
	data, err := io.ReadAll(io.LimitReader(resp.Body, lim+1))
	if err != nil {
		return nil, refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the plugin's answer was cut short: %s", oneLine(err.Error(), 160))
	}
	if int64(len(data)) > lim {
		return nil, refuse(http.StatusBadGateway, api.CodePluginLimit, "the plugin's answer is larger than the endpoint %s allows (%d bytes)", ep.Name, lim)
	}
	return &answer{Status: resp.StatusCode, Header: allowedResponse(resp.Header, drop), Body: data}, nil
}

// readBody reads a request's body within the endpoint's limit: a larger one is refused (413) without reading it all.
func readBody(req *http.Request, ep Endpoint) ([]byte, *Refusal) {
	if req.ContentLength > ep.MaxRequest {
		return nil, refuse(http.StatusRequestEntityTooLarge, api.CodePluginLimit, "the request's body is larger than the endpoint %s allows (%d bytes)", ep.Name, ep.MaxRequest)
	}
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, ep.MaxRequest+1))
	if err != nil {
		return nil, refuse(http.StatusBadRequest, api.CodePluginLimit, "the request's body could not be read: %s", oneLine(err.Error(), 120))
	}
	if int64(len(data)) > ep.MaxRequest {
		return nil, refuse(http.StatusRequestEntityTooLarge, api.CodePluginLimit, "the request's body is larger than the endpoint %s allows (%d bytes)", ep.Name, ep.MaxRequest)
	}
	return data, nil
}

// writeAnswer writes an http answer to a connection and says that the connection ends (one request for each connection).
func writeAnswer(w io.Writer, a *answer) error {
	var buf bytes.Buffer
	text := http.StatusText(a.Status)
	if text == "" {
		text = "Status"
	}
	fmt.Fprintf(&buf, "HTTP/1.1 %d %s\r\n", a.Status, text)
	h := a.Header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Del("Content-Length")
	h.Set("Content-Length", fmt.Sprint(len(a.Body)))
	h.Set("Connection", "close")
	if err := h.Write(&buf); err != nil {
		return err
	}
	buf.WriteString("\r\n")
	buf.Write(a.Body)
	_, err := w.Write(buf.Bytes())
	return err
}

// refusalAnswer is a refusal as an http answer: a small JSON body with the code, in the daemon's words.
func refusalAnswer(r *Refusal) *answer {
	b, _ := json.Marshal(map[string]string{"error": r.Message, "code": r.Code})
	return &answer{Status: r.Status, Header: http.Header{"Content-Type": {"application/json"}, "Wei-Refused": {r.Code}}, Body: append(b, '\n')}
}

type readSeeker = io.ReadSeeker

func newBytesReader(b []byte) io.ReadSeeker { return bytes.NewReader(b) }
