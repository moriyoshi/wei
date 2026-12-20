package introspect

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// lineConn is a connection that reads a fixed input and keeps what is written.
type lineConn struct {
	r  *bytes.Reader
	mu sync.Mutex
	w  bytes.Buffer
}

func (c *lineConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *lineConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.w.Write(p)
}

// Whatever a machine sends, the gateway doesn't panic or hang, every answer is one line of JSON-RPC, and no call reaches a tool with
// another machine or another environment than the machine's own.
func FuzzGatewayInput(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n",
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"logs_search","arguments":{"machine":"db"}}}` + "\n",
		`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"screen_input","arguments":{"handle":"scr_own"}}}` + "\n",
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}` + "\n[1,2]\n{\n\r\n\n",
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"usage_get","arguments":{"Machine":"db","machine":"web","environment":"x"}}}` + "\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := &stubProvider{handles: map[string][2]string{"scr_own": {"shop", "web"}}}
		gw, _ := gwFor(p, web, grant("observe", api.IntrospectSelf), grant("screen-control", api.IntrospectSelf), grant("terminal", api.IntrospectSelf))
		gw.Limits = Limits{MaxRequestBytes: 4096, CallTimeout: time.Second}
		c := &lineConn{r: bytes.NewReader(data)}
		done := make(chan struct{})
		go func() {
			defer close(done)
			gw.Serve(context.Background(), c, web, NewGate(Limits{CallsPerMinute: 1 << 20}, nil))
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the gateway did not finish")
		}
		c.mu.Lock()
		out := c.w.String()
		c.mu.Unlock()
		for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			if line == "" {
				continue
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal([]byte(line), &m); err != nil || string(m["jsonrpc"]) != `"2.0"` {
				t.Fatalf("not a JSON-RPC message: %.200q", line)
			}
			if _, ok := m["id"]; !ok {
				t.Fatalf("no id: %.200q", line)
			}
		}
		for _, call := range p.calls {
			if e, m := call.Args["environment"], call.Args["machine"]; (e != nil && e != "shop") || (m != nil && m != "web") {
				t.Fatalf("a call reached %s with %v", call.Tool, call.Args)
			}
			if len(call.Caller.Environments) != 1 || call.Caller.Environments[0] != "shop" || call.Caller.AllEnvironments {
				t.Fatalf("%+v", call.Caller)
			}
		}
	})
}
