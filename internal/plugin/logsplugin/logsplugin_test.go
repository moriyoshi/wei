package logsplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/logsrv"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// The program (package logsrv, a leaf) and the manifest (here) say the same paths and headers.
func TestTheProgramAndTheManifestAgree(t *testing.T) {
	for name, pair := range map[string][2]string{
		"logs":    {logsrv.PathLogs, plugin.SinkPathLogs},
		"traces":  {logsrv.PathTraces, plugin.SinkPathTraces},
		"metrics": {logsrv.PathMetrics, plugin.SinkPathMetrics},
		"store":   {logsrv.PathStore, plugin.QueryPathStore},
		"forget":  {logsrv.PathForget, plugin.QueryPathForget},
		"caller":  {logsrv.HeaderCaller, manifest.SinkHeaderCaller},
		"env":     {logsrv.HeaderEnvironment, manifest.SinkHeaderEnvironment},
		"machine": {logsrv.HeaderMachine, manifest.SinkHeaderMachine},
		"source":  {logsrv.HeaderLogSource, manifest.SinkHeaderLogSource},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: the program says %q, the manifest %q", name, pair[0], pair[1])
		}
	}
	if manifest.SinkSourceOTLP != "otlp" || manifest.SinkSourceJournal != "journal" || manifest.SinkSourceConsole != "console" {
		t.Error("the sources of a delivery changed: the handler spells them out")
	}
}

func TestTheManifestIsAValidFirstPartyOne(t *testing.T) {
	m := Manifest().Normalize()
	if err := m.Validate(); err != nil {
		t.Fatalf("%v", err)
	}
	if m.OTLPSink == nil || !m.IsQuery() || !m.ReadsWhileStopped || m.Image.Entry != Entry {
		t.Errorf("%+v", m)
	}
	// A package that someone else made cannot be a store: the daemon sends the whole of an environment's logs to it.
	third := Manifest().Normalize()
	third.Image = plugin.Image{Kind: api.PluginImagePackage}
	if err := third.Validate(); err == nil {
		t.Error("a third-party package with a store endpoint was accepted")
	}
}

func TestSettingsAreReadWithTheirRanges(t *testing.T) {
	o := logsrv.OptionsOf(nil)
	if o.Retention != 168*time.Hour || o.MaxBytes != 512<<20 {
		t.Errorf("%+v", o)
	}
	o = logsrv.OptionsOf(map[string]string{"retention_hours": "24", "max_mib": "64"})
	if o.Retention != 24*time.Hour || o.MaxBytes != 64<<20 {
		t.Errorf("%+v", o)
	}
	o = logsrv.OptionsOf(map[string]string{"retention_hours": "0", "max_mib": "x"})
	if o.Retention != 168*time.Hour || o.MaxBytes != 512<<20 {
		t.Errorf("out of range: %+v", o)
	}
}

func serveOn(t *testing.T, dir string) (string, context.CancelFunc, chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ln, plugin.ServeEnv{DataDir: dir, Environment: "shop"}) }()
	return ln.Addr().String(), cancel, done
}

func store(t *testing.T, addr string, req remote.Request) remote.Response {
	t.Helper()
	b, _ := json.Marshal(req)
	hr, _ := http.NewRequest("POST", "http://"+addr+"/v1/store", bytes.NewReader(b))
	hr.Header.Set("Wei-Caller", "daemon")
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	var r remote.Response
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("%d %s", resp.StatusCode, out)
	}
	return r
}

// The fake engine runs the plugin in the daemon's process over a memory store: what it keeps survives the plugin being stopped and started (a volume
// would), and a data folder that was emptied starts a new store.
func TestTheInProcessPluginKeepsItsDataBetweenRuns(t *testing.T) {
	dir := t.TempDir()
	addr, cancel, done := serveOn(t, dir)
	for i := 0; i < 50 && func() bool {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			c.Close()
		}
		return err != nil
	}(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	body := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d","severityNumber":9,"body":{"stringValue":"kept"}}]}]}]}`, time.Now().UnixNano())
	hr, _ := http.NewRequest("POST", "http://"+addr+"/v1/logs", bytes.NewReader([]byte(body)))
	for k, v := range map[string]string{"Wei-Caller": "daemon", "Wei-Environment": "shop", "Wei-Machine": "a", "Wei-Log-Source": "otlp", "Content-Type": "application/json"} {
		hr.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	resp.Body.Close()
	q, _ := json.Marshal(map[string]any{"key": logstore.Key{Env: "shop", Machine: "a"}, "query": logstore.Query{Limit: 10}})
	count := func(addr string) int {
		r := store(t, addr, remote.Request{Op: remote.OpQuery, Params: q})
		if r.Err != nil {
			t.Fatalf("%+v", r.Err)
		}
		var p logstore.Page
		_ = json.Unmarshal(r.Result, &p)
		return len(p.Records)
	}
	if n := count(addr); n != 1 {
		t.Fatalf("%d records", n)
	}
	cancel()
	<-done
	addr, cancel, done = serveOn(t, dir)
	waitDial(t, addr)
	if n := count(addr); n != 1 {
		t.Errorf("after a restart: %d records", n)
	}
	cancel()
	<-done
	_ = os.RemoveAll(dir)
	_ = os.MkdirAll(filepath.Join(dir), 0o700)
	addr, cancel, done = serveOn(t, dir)
	defer func() { cancel(); <-done }()
	waitDial(t, addr)
	if n := count(addr); n != 0 {
		t.Errorf("after the data was deleted: %d records", n)
	}
}

func waitDial(t *testing.T, addr string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("not listening")
}
