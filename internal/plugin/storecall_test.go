package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/pluginstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/logsplugin"
)

// storeRig is a plugin service that has the log store plugin in its registry (it runs in this process over a memory store, as in the fake engine), with the
// daemon's routing store bound to it.
type storeRig struct {
	*rig
	store *pluginstore.Store
}

func newStoreRig(t *testing.T) *storeRig {
	t.Helper()
	p := logsplugin.Plugin(nil, nil)
	// The stub engine runs plugins that have no box image (the service's handling of a box is tested in boximage_test.go).
	p.Manifest.Image = plugin.Image{}
	p.Image = func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil }
	reg, err := plugin.NewRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, eng: newStub(t, reg), vol: &stubVolumes{}, reg: reg, dir: t.TempDir()}
	r.open(nil)
	st := pluginstore.New()
	st.Bind(r.svc)
	t.Cleanup(func() { _ = st.Close() })
	return &storeRig{rig: r, store: st}
}

func (s *storeRig) enable(machines ...string) {
	s.t.Helper()
	m, _ := s.svc.Manifest(logsplugin.Name)
	req := api.PluginSetRequest{Enabled: true, Accept: m.Hash}
	if len(machines) > 0 {
		req.Machines = &api.PluginMachines{Names: machines}
	}
	if _, err := s.svc.Set(context.Background(), "shop", logsplugin.Name, req, "person"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *storeRig) state() string {
	v, _ := s.svc.View(context.Background(), "shop", logsplugin.Name)
	return v.State
}

func entry(msg string) api.LogRecord {
	now := time.Now().UTC()
	return api.LogRecord{Kind: api.LogKindEntry, Time: now, ReceivedAt: now, Message: msg}
}

var kA = logstore.Key{Env: "shop", Machine: "web"}

func TestWithNoStoreTurnedOnTheCallsSayWhatToDo(t *testing.T) {
	s := newStoreRig(t)
	var ns *logstore.NoStoreError
	_, err := s.store.Query(context.Background(), kA, logstore.Query{})
	if !errors.Is(err, logstore.ErrUnavailable) || !errors.As(err, &ns) || ns.Asleep {
		t.Fatalf("%v", err)
	}
	if want := logsplugin.Name; !strings.Contains(ns.Reason, want) {
		t.Errorf("the reason does not name the plugin to turn on: %q", ns.Reason)
	}
	if s.svc.HasStore("shop") {
		t.Error("HasStore with the plugin off")
	}
	s.enable()
	if !s.svc.HasStore("shop") {
		t.Error("no HasStore with the plugin on")
	}
}

// The plugin runs while a machine does and stops after its grace; a read starts it, and finds what was kept; a status or an append does not start it.
func TestAStoppedStoreIsStartedByARead(t *testing.T) {
	s := newStoreRig(t)
	s.enable()
	s.eng.setMachines(running("web"))
	s.wait("the store running", func() bool { return s.state() == api.PluginRunning })
	ctx := context.Background()
	if _, _, err := s.store.Append(ctx, kA, []api.LogRecord{entry("one")}, nil); err != nil {
		t.Fatal(err)
	}
	s.eng.setMachines()
	s.wait("the store stopped", func() bool { return s.state() == api.PluginStopped })

	if _, err := s.store.MachineUsage(ctx, kA); !logstore.Asleep(err) {
		t.Errorf("a status of a stopped store: %v", err)
	}
	if _, _, err := s.store.Append(ctx, kA, []api.LogRecord{entry("two")}, nil); !logstore.Asleep(err) {
		t.Errorf("an append to a stopped store: %v", err)
	}
	if s.state() != api.PluginStopped {
		t.Fatalf("something woke it: %s", s.state())
	}
	pg, err := s.store.Query(ctx, kA, logstore.Query{})
	if err != nil || len(pg.Records) != 1 || pg.Records[0].Message != "one" {
		t.Fatalf("a read: %+v %v", pg, err)
	}
	if s.state() != api.PluginRunning {
		t.Errorf("a read left the store %s", s.state())
	}
}

// A machine that is destroyed while the store sleeps is forgotten when it wakes; the order to forget is kept (a tombstone) until it was carried out.
func TestForgettingAMachineWaitsForTheStoreToWake(t *testing.T) {
	s := newStoreRig(t)
	s.enable()
	s.eng.setMachines(running("web"), running("db"))
	s.wait("the store running", func() bool { return s.state() == api.PluginRunning })
	ctx := context.Background()
	kB := logstore.Key{Env: "shop", Machine: "db"}
	for _, k := range []logstore.Key{kA, kB} {
		if _, _, err := s.store.Append(ctx, k, []api.LogRecord{entry("kept")}, nil); err != nil {
			t.Fatal(err)
		}
	}
	s.eng.setMachines()
	s.wait("the store stopped", func() bool { return s.state() == api.PluginStopped })
	s.store.Forget(ctx, kA)
	if ts := s.svc.Tombstones("shop"); ts[logsplugin.Name] != 1 {
		t.Fatalf("tombstones: %v", ts)
	}
	s.wait("the order carried out", func() bool { return s.svc.Tombstones("shop")[logsplugin.Name] == 0 })
	pg, err := s.store.Query(ctx, kA, logstore.Query{})
	if err != nil || len(pg.Records) != 0 {
		t.Errorf("the machine was not forgotten: %+v %v", pg, err)
	}
	if pg, err := s.store.Query(ctx, kB, logstore.Query{}); err != nil || len(pg.Records) != 1 {
		t.Errorf("another machine's records: %+v %v", pg, err)
	}
}

// A store turned on for some machines keeps no others'.
func TestAStoreTurnedOnForSomeMachinesKeepsNoOthers(t *testing.T) {
	s := newStoreRig(t)
	s.enable("web")
	s.eng.setMachines(running("web"), running("db"))
	s.wait("the store running", func() bool { return s.state() == api.PluginRunning })
	ctx := context.Background()
	if _, _, err := s.store.Append(ctx, kA, []api.LogRecord{entry("in scope")}, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.store.Append(ctx, logstore.Key{Env: "shop", Machine: "db"}, []api.LogRecord{entry("out of scope")}, nil)
	var ns *logstore.NoStoreError
	if !errors.As(err, &ns) || !strings.Contains(ns.Reason, "db") {
		t.Errorf("a machine out of scope: %v", err)
	}
}

// What the routing store carries is the store protocol's bytes: the plugin's answer is the protocol's.
func TestTheCallCarriesTheProtocol(t *testing.T) {
	s := newStoreRig(t)
	s.enable()
	s.eng.setMachines(running("web"))
	s.wait("the store running", func() bool { return s.state() == api.PluginRunning })
	b, _ := json.Marshal(remote.Request{Op: "ping"})
	out, err := s.svc.StoreCall(context.Background(), "shop", "", false, b)
	if err != nil {
		t.Fatal(err)
	}
	var resp remote.Response
	if err := json.Unmarshal(out, &resp); err != nil || resp.Err != nil {
		t.Errorf("%s %v", out, err)
	}
}

// The store's container has the memory the manifest says (256 MiB), and a person's setting memory-mib raises it for a busy environment: the container
// is told the new figure when the plugin starts again, and a figure outside the bounds is refused naming the field.
func TestTheMemorySettingChangesTheContainersMemory(t *testing.T) {
	s := newStoreRig(t)
	ctx := context.Background()
	s.enable()
	s.eng.setMachines(running("web"))
	s.wait("the store running", func() bool { return s.state() == api.PluginRunning })
	if mk := s.eng.made("shop", logsplugin.Name); mk.MemoryMiB != 256 || mk.CPUs != 1 {
		t.Fatalf("the container by default: %d MiB, %d CPUs", mk.MemoryMiB, mk.CPUs)
	}
	for _, bad := range []string{"64", "127", "4097", "lots"} {
		_, err := s.svc.SetSettings(ctx, "shop", logsplugin.Name, api.PluginSettingsRequest{Config: map[string]string{api.LogsSettingMemoryMiB: bad}}, "person")
		var fe *plugin.FieldError
		if !errors.As(err, &fe) || fe.Pointer != "/config/"+api.LogsSettingMemoryMiB {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := s.svc.SetSettings(ctx, "shop", logsplugin.Name, api.PluginSettingsRequest{Config: map[string]string{api.LogsSettingMemoryMiB: "1024"}}, "person"); err != nil {
		t.Fatal(err)
	}
	s.wait("the container has the new memory", func() bool {
		return s.eng.made("shop", logsplugin.Name).MemoryMiB == 1024 && s.state() == api.PluginRunning
	})
	// Back to the default: the figure goes back.
	if _, err := s.svc.SetSettings(ctx, "shop", logsplugin.Name, api.PluginSettingsRequest{Config: map[string]string{}}, "person"); err != nil {
		t.Fatal(err)
	}
	s.wait("the container has the default again", func() bool {
		return s.eng.made("shop", logsplugin.Name).MemoryMiB == 256 && s.state() == api.PluginRunning
	})
}
