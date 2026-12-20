package egress

import (
	"bufio"
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// FuzzInspectedRequest feeds arbitrary bytes to what the inspection does with a request that a machine sent: read it the way
// the relay does (a limited head), judge it, and add the host's headers. Whatever the bytes, a request that the rule lets
// through has a method and a path the rule lists, a Host that the rule names, exactly one header of each that the rule adds,
// with the host's value and none of the machine's, and no header of a proxy.
//
// Run it with a cap on memory: systemd-run --user --scope -p MemoryMax=2G go test ./internal/egress -run '^$' -fuzz FuzzInspectedRequest -fuzztime 20s
func FuzzInspectedRequest(f *testing.F) {
	for _, s := range []string{
		"GET /v1/a HTTP/1.1\r\nHost: api.example.org\r\n\r\n",
		"GET /v1/a HTTP/1.1\r\nHost: api.example.org\r\nAuthorization: x\r\nauthorization: y\r\nX_Api_Key: z\r\n\r\n",
		"POST /v1/a HTTP/1.1\r\nHost: api.example.org\r\nContent-Length: 3\r\n\r\nabc",
		"GET /v1/../admin HTTP/1.1\r\nHost: api.example.org\r\n\r\n",
		"GET /v1/%2e%2e/admin HTTP/1.1\r\nHost: api.example.org\r\n\r\n",
		"GET http://evil.example.net/v1/a HTTP/1.1\r\nHost: api.example.org\r\n\r\n",
		"GET /v1/a HTTP/1.1\r\nHost: api.example.org\r\nHost: evil.example.net\r\n\r\n",
		"GET /v1/a HTTP/1.1\r\nHost: API.example.org.\r\nProxy-Authorization: p\r\nProxy-Connection: keep-alive\r\n\r\n",
		"GET /v1/a HTTP/1.1\r\nHost: api.example.org\r\n Authorization: folded\r\n\r\n",
	} {
		f.Add([]byte(s))
	}
	sec := &Secrets{m: map[string]map[string]string{"r1": {"authorization": "Bearer HOST", "x-api-key": "HOSTKEY"}}}
	rule := Rule{ID: "r1", Host: "api.example.org", Action: Allow, Source: SourcePerson, Proto: "tcp", Inspect: true, Methods: []string{"GET"},
		PathPrefixes: []string{"/v1/"}, Credentials: []string{"Authorization", "X-Api-Key"}}
	if err := rule.Valid(); err != nil {
		f.Fatal(err)
	}
	rules := []Rule{rule}
	f.Fuzz(func(t *testing.T, in []byte) {
		lim := &headLimit{r: bytes.NewReader(in), n: maxHTTPHead}
		req, err := http.ReadRequest(bufio.NewReaderSize(lim, 4096))
		if err != nil {
			return
		}
		host := RequestHost(req)
		ok, _ := judgeRequest(req, host, rules)
		if len(ok) == 0 {
			return
		}
		if host != "api.example.org" {
			t.Fatalf("a host the rule does not name was judged allowed: %q", host)
		}
		// "/v1" is under the prefix "/v1/": the rule means the folder, and its own name is the folder.
		if p, _, _ := strings.Cut(req.RequestURI, "?"); req.Method != "GET" || !(strings.HasPrefix(p, "/v1/") || p == "/v1") {
			t.Fatalf("allowed: %s %q", req.Method, req.RequestURI)
		}
		path, _, _ := strings.Cut(req.RequestURI, "?")
		for _, seg := range strings.Split(path, "/") {
			if seg == ".." || strings.EqualFold(seg, "%2e%2e") {
				t.Fatalf("allowed a path that climbs: %q", req.RequestURI)
			}
		}
		if miss := applyCredentials(req, ok, sec); miss != "" {
			t.Fatalf("missing %q", miss)
		}
		dropProxyHeaders(req.Header)
		for k, v := range req.Header {
			l := strings.ToLower(strings.ReplaceAll(k, "_", "-"))
			if strings.HasPrefix(l, "proxy-") {
				t.Fatalf("a proxy header stays: %q", k)
			}
			switch l {
			case "authorization":
				if !slices.Equal(v, []string{"Bearer HOST"}) || k != "Authorization" {
					t.Fatalf("Authorization %q = %q", k, v)
				}
			case "x-api-key":
				if !slices.Equal(v, []string{"HOSTKEY"}) || k != "X-Api-Key" {
					t.Fatalf("X-Api-Key %q = %q", k, v)
				}
			}
		}
		if len(req.Header.Values("Authorization")) != 1 || len(req.Header.Values("X-Api-Key")) != 1 {
			t.Fatalf("the host's headers are not there once: %v", req.Header)
		}
	})
}
