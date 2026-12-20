package logsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

func do(t *testing.T, srv *httptest.Server, method, path, ctype string, hdr map[string]string, body []byte) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
	req.Header.Set("Wei-Caller", "daemon")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func transport(t *testing.T, srv *httptest.Server) remote.Transport {
	return func(ctx context.Context, req remote.Request) (remote.Response, error) {
		b, _ := json.Marshal(req)
		code, out := do(t, srv, "POST", PathStore, "application/json", nil, b)
		if code != 200 {
			return remote.Response{}, fmt.Errorf("%w: %d %s", logstore.ErrUnavailable, code, out)
		}
		var r remote.Response
		return r, json.Unmarshal(out, &r)
	}
}

// The suite of the interface, through the handler: the store protocol over HTTP, the checks on append, a memory store behind it.
func TestSuiteThroughTheHandler(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store {
		h := &Handler{Store: memstore.New(o)}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		c := remote.NewClient(transport(t, srv))
		t.Cleanup(func() { c.Close() })
		return c
	})
}

var hdr = map[string]string{"Wei-Environment": "e", "Wei-Machine": "m1", "Wei-Log-Source": "otlp"}

const logBody = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"},"x":1},{"key":"wei.machine","value":{"stringValue":"liar"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d","severityNumber":9,"body":{"stringValue":"hello from the app"}}]}]}]}`

func TestIngestStampsTheIdentityAndRefusesWhatIsNotTheDaemons(t *testing.T) {
	st := memstore.New(logstore.Options{})
	srv := httptest.NewServer(&Handler{Store: st})
	defer srv.Close()
	body := []byte(fmt.Sprintf(logBody, time.Now().UnixNano()))
	if code, out := do(t, srv, "POST", PathLogs, "application/json", hdr, body); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	p, err := st.Query(context.Background(), logstore.Key{Env: "e", Machine: "m1"}, logstore.Query{})
	if err != nil || len(p.Records) != 1 || p.Records[0].Message != "hello from the app" || p.Records[0].Source != api.LogFromOTLP {
		t.Fatalf("%+v %v", p, err)
	}
	for k, v := range p.Records[0].Fields {
		if strings.HasPrefix(k, "wei.") && v == "liar" {
			t.Errorf("the guest's claim of a machine was kept: %s=%s", k, v)
		}
	}
	if other, _ := st.Query(context.Background(), logstore.Key{Env: "e", Machine: "liar"}, logstore.Query{}); len(other.Records) != 0 {
		t.Errorf("a record landed with the machine the guest named: %+v", other)
	}
	for name, c := range map[string]struct {
		ctype string
		h     map[string]string
		body  string
		want  int
	}{
		"not OTLP":          {"application/json", hdr, "nope", 400},
		"another type":      {"text/plain", hdr, "x", 415},
		"no machine":        {"application/json", map[string]string{"Wei-Environment": "e", "Wei-Log-Source": "otlp"}, string(body), 400},
		"a hostile machine": {"application/json", map[string]string{"Wei-Environment": "e", "Wei-Machine": "../x", "Wei-Log-Source": "otlp"}, string(body), 400},
		"no source":         {"application/json", map[string]string{"Wei-Environment": "e", "Wei-Machine": "m1"}, string(body), 400},
		"not the daemon":    {"application/json", map[string]string{"Wei-Caller": "person", "Wei-Environment": "e", "Wei-Machine": "m1", "Wei-Log-Source": "otlp"}, string(body), 403},
	} {
		if code, out := do(t, srv, "POST", PathLogs, c.ctype, c.h, []byte(c.body)); code != c.want {
			t.Errorf("%s: %d %s, want %d", name, code, out, c.want)
		}
	}
}

// The journal's records come through the store endpoint, and are checked again there: a record that is too long is cut, a label has no control character,
// and what only the OTLP path sets (a trace id) is cleared.
func TestAppendThroughTheStoreEndpointIsCheckedAgain(t *testing.T) {
	st := memstore.New(logstore.Options{})
	srv := httptest.NewServer(&Handler{Store: st})
	defer srv.Close()
	c := remote.NewClient(transport(t, srv))
	k := logstore.Key{Env: "e", Machine: "m1"}
	now := time.Now().UTC()
	long := strings.Repeat("x", api.LogMaxMessage+500)
	_, _, err := c.Append(context.Background(), k, []api.LogRecord{{Kind: api.LogKindEntry, Time: now, ReceivedAt: now, Unit: "a\x01b.service", Message: long, TraceID: "0102030405060708090a0b0c0d0e0f10"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := st.Query(context.Background(), k, logstore.Query{})
	if len(p.Records) != 1 {
		t.Fatalf("%+v", p)
	}
	r := p.Records[0]
	if len(r.Message) > api.LogMaxMessage || !r.Truncated || strings.ContainsRune(r.Unit, 1) || r.TraceID != "" {
		t.Errorf("not checked again: unit %q trace %q truncated %v len %d", r.Unit, r.TraceID, r.Truncated, len(r.Message))
	}
	// Traces and metrics are not taken here: they come through the sink endpoints, where they are checked.
	if err := c.IngestTelemetry(context.Background(), k, 'T', []byte("x")); err == nil {
		t.Error("telemetry was taken through the store endpoint")
	}
}

func TestForgetAndHealth(t *testing.T) {
	st := memstore.New(logstore.Options{})
	srv := httptest.NewServer(&Handler{Store: st})
	defer srv.Close()
	do(t, srv, "POST", PathLogs, "application/json", hdr, []byte(fmt.Sprintf(logBody, time.Now().UnixNano())))
	if code, out := do(t, srv, "POST", PathForget, "application/json", map[string]string{"Wei-Environment": "e"}, []byte(`{"machine":"m1"}`)); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	if p, _ := st.Query(context.Background(), logstore.Key{Env: "e", Machine: "m1"}, logstore.Query{}); len(p.Records) != 0 {
		t.Errorf("after forget: %+v", p)
	}
	if code, _ := do(t, srv, "POST", PathForget, "application/json", map[string]string{"Wei-Environment": "e"}, []byte(`{"machine":"../x"}`)); code != 400 {
		t.Errorf("a hostile machine: %d", code)
	}
	code, out := do(t, srv, "GET", PathHealth, "", nil, nil)
	var rep Report
	if code != 200 || json.Unmarshal(out, &rep) != nil || rep.Worst() != api.PluginHealthOK {
		t.Errorf("health: %d %s", code, out)
	}
}

// The program's buffers follow the container's memory (a quarter of it), and the databases kept open follow the buffers, so that each has its 8 MiB at least
// and the two cannot disagree when a person raises the memory.
func TestBuffersFollowTheContainersMemory(t *testing.T) {
	for _, c := range []struct {
		limit, buffer uint64
		open          int
	}{{0, 64, 8}, {128, 32, 4}, {256, 64, 8}, {512, 128, 16}, {1024, 256, 16}, {4096, 1024, 16}} {
		if got := BufferMiB(c.limit); got != c.buffer {
			t.Errorf("limit %d: buffers %d, want %d", c.limit, got, c.buffer)
		}
		if got := MaxOpenFor(BufferMiB(c.limit)); got != c.open {
			t.Errorf("limit %d: %d open, want %d", c.limit, got, c.open)
		}
		if b := BufferMiB(c.limit); c.limit != 0 && b*3 >= c.limit {
			t.Errorf("limit %d: the buffers (%d) are not a small part of the memory", c.limit, b)
		}
	}
	if DefaultMemoryMiB != 256 || MinMemoryMiB != 128 {
		t.Error("the container's memory defaults changed; the doc and the manifest say 256 and 128")
	}
}
