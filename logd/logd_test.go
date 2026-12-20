package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/logsrv"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

var bin string // the program, built once

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "logd")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "logd")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Printf("build: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func run(t *testing.T, addr, data string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"--listen=" + addr, "--data=" + data}, args...)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// start runs the program on a new directory; it is stopped (SIGTERM) at the end of the test.
func start(t *testing.T, data string, args ...string) (*exec.Cmd, string) {
	t.Helper()
	addr := freeAddr(t)
	cmd := run(t, addr, data, args...)
	t.Cleanup(func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() })
	waitUp(t, addr)
	return cmd, addr
}

func waitUp(t *testing.T, addr string) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the program did not listen")
}

func call(method, addr, path, ctype string, hdr map[string]string, body []byte) (*http.Response, []byte, error) {
	req, _ := http.NewRequest(method, "http://"+addr+path, bytes.NewReader(body))
	req.Header.Set("Wei-Caller", "daemon")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b, nil
}

// transport is how the daemon carries the store protocol to the plugin: one POST /v1/store for each request.
func transport(addr string) remote.Transport {
	return func(ctx context.Context, req remote.Request) (remote.Response, error) {
		b, _ := json.Marshal(req)
		resp, out, err := call("POST", addr, "/v1/store", "application/json", nil, b)
		if err != nil {
			return remote.Response{}, fmt.Errorf("%w: %v", logstore.ErrUnavailable, err)
		}
		if resp.StatusCode != 200 {
			return remote.Response{}, fmt.Errorf("%w: %s", logstore.ErrUnavailable, out)
		}
		var r remote.Response
		return r, json.Unmarshal(out, &r)
	}
}

// The suite of the interface, through the program: the protocol over HTTP, the handler, IMBH.
func TestSuiteThroughTheProgram(t *testing.T) {
	storetest.Run(t, func(t *testing.T, o logstore.Options) logstore.Store {
		// The options of the store are settings of the program; the suite's clock is a virtual one, so the program is
		// told the retention and size, and its clock is the real one: the suite's retention by age uses a
		// clock the program does not have.
		if o.Retention != 0 || o.MaxBytes != 0 {
			t.Skip("the retention tests move a clock: they run on the store itself (package imbhstore)")
		}
		// The suite's records are dated by its virtual clock, long before now: the program is told to keep them.
		_, addr := start(t, t.TempDir(), "--retention=876000h")
		c := remote.NewClient(transport(addr))
		t.Cleanup(func() { c.Close() })
		return c
	})
}

var ctx = context.Background()
var k1 = logstore.Key{Env: "e", Machine: "m1"}

func rec(i int) api.LogRecord {
	now := time.Now().UTC()
	return api.LogRecord{Kind: api.LogKindEntry, Time: now, ReceivedAt: now, Severity: api.LogInfo, Unit: "u", Message: fmt.Sprint("line ", i)}
}

// kill -9 of the program: what was acknowledged is there after a restart, the calls fail meanwhile and work again.
func TestKillAndRestart(t *testing.T) {
	data := t.TempDir()
	addr := freeAddr(t)
	cmd := run(t, addr, data)
	waitUp(t, addr)
	c := remote.NewClient(transport(addr))
	defer c.Close()
	acked := 0
	for i := 0; i < 20; i++ {
		if _, _, err := c.Append(ctx, k1, []api.LogRecord{rec(i), rec(i)}, &logstore.Checkpoint{Cursor: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
		acked += 2
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, _, err := c.Append(ctx, k1, []api.LogRecord{rec(0)}, nil); err == nil {
		t.Fatal("an append succeeded with the program gone")
	}
	cmd2 := run(t, addr, data)
	defer func() { _ = cmd2.Process.Signal(syscall.SIGTERM); _ = cmd2.Wait() }()
	waitUp(t, addr)
	p, err := c.Query(ctx, k1, logstore.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Records) != acked {
		t.Errorf("after kill -9: %d records, %d were acknowledged", len(p.Records), acked)
	}
	cp, ok, _ := c.Checkpoint(ctx, k1)
	if !ok || cp.Cursor != "19" {
		t.Errorf("checkpoint after kill -9: %+v %v", cp, ok)
	}
}

// What the daemon delivers (a body of OTLP and the machine in headers) is parsed and kept by the program, and read back through the store protocol; a
// body that is not OTLP is a 400; a call that is not the daemon's is refused; the machine can be forgotten.
func TestIngestAndForget(t *testing.T) {
	_, addr := start(t, t.TempDir())
	hdr := map[string]string{"Wei-Environment": "e", "Wei-Machine": "m1", "Wei-Log-Source": "otlp"}
	body := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"` +
		fmt.Sprint(time.Now().UnixNano()) + `","severityNumber":9,"body":{"stringValue":"hello from the app"}}]}]}]}`
	resp, out, err := call("POST", addr, "/v1/logs", "application/json", hdr, []byte(body))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("ingest: %v %v %s", err, resp, out)
	}
	c := remote.NewClient(transport(addr))
	defer c.Close()
	p, err := c.Query(ctx, k1, logstore.Query{Limit: 100})
	if err != nil || len(p.Records) != 1 || !strings.Contains(p.Records[0].Message, "hello from the app") {
		t.Fatalf("read back: %+v %v", p, err)
	}
	if resp, out, _ := call("POST", addr, "/v1/logs", "application/json", hdr, []byte("not json")); resp == nil || resp.StatusCode != 400 {
		t.Errorf("a body that is not OTLP: %v %s", resp, out)
	}
	if resp, _, _ := call("POST", addr, "/v1/logs", "text/plain", hdr, []byte("x")); resp == nil || resp.StatusCode != 415 {
		t.Errorf("a content type that is not OTLP: %v", resp)
	}
	notDaemon := map[string]string{"Wei-Caller": "person", "Wei-Environment": "e", "Wei-Machine": "m1", "Wei-Log-Source": "otlp"}
	if resp, _, _ := call("POST", addr, "/v1/logs", "application/json", notDaemon, []byte(body)); resp == nil || resp.StatusCode != 403 {
		t.Errorf("a caller that is not the daemon: %v", resp)
	}
	resp, out, err = call("POST", addr, "/v1/forget", "application/json", map[string]string{"Wei-Environment": "e"}, []byte(`{"machine":"m1"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("forget: %v %v %s", err, resp, out)
	}
	if p, _ := c.Query(ctx, k1, logstore.Query{Limit: 100}); len(p.Records) != 0 {
		t.Errorf("after forget: %+v", p)
	}
	_, hb, err := call("GET", addr, "/v1/health", "", nil, nil)
	var rep logsrv.Report
	if err != nil || json.Unmarshal(hb, &rep) != nil || rep.Worst() != api.PluginHealthOK {
		t.Errorf("health: %s %v", hb, err)
	}
}

func TestSelftestAndVersion(t *testing.T) {
	out, err := exec.Command(bin, "--selftest").Output()
	if err != nil || !json.Valid(out) {
		t.Fatalf("--selftest: %v %s", err, out)
	}
	if out, err := exec.Command(bin, "--version").Output(); err != nil || !strings.HasPrefix(string(out), "wei-logd ") {
		t.Errorf("--version: %v %s", err, out)
	}
}
