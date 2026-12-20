package manifest

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// withStore is a sink that also answers the store protocol: the manifest of the log store plugin, in small.
func withStore() Manifest {
	m := withSink()
	sock := Listener{Kind: ListenSocket}
	m.Endpoints = append(m.Endpoints,
		Endpoint{Name: "store", Kind: api.PluginEndpointHTTP, Callers: []string{"daemon"}, Methods: []string{"POST"}, Path: QueryPathStore, Listener: sock, MaxRequest: 16 << 20, MaxResponse: 16 << 20},
		Endpoint{Name: "forget", Kind: api.PluginEndpointHTTP, Callers: []string{"daemon"}, Methods: []string{"POST"}, Path: QueryPathForget, Listener: sock})
	m.OTLPQuery = &OTLPQuery{Store: "store", Forget: "forget"}
	m.ReadsWhileStopped = true
	return m
}

func TestAStoreManifestValidatesAndIsViewed(t *testing.T) {
	m := withStore()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if !m.IsQuery() || !m.IsQueryEndpoint("store") || !m.IsQueryEndpoint("forget") || m.IsQueryEndpoint("ingest-logs") || m.IsQueryEndpoint("") {
		t.Fatal("IsQuery / IsQueryEndpoint")
	}
	v := m.View("d", "r")
	if v.OTLPQuery == nil || v.OTLPQuery.Store != "store" || !v.ReadsWhileStopped {
		t.Fatalf("%+v", v)
	}
	// The hash covers what makes it a store.
	h := m.Hash("d")
	n := withStore()
	n.ReadsWhileStopped = false
	if n.Hash("d") == h {
		t.Error("reads_while_stopped is not in the hash")
	}
}

func TestAStoreManifestIsRefusedWhenItIsNotTheDaemonsAlone(t *testing.T) {
	for name, c := range map[string]struct {
		tweak func(*Manifest)
		want  string
	}{
		"a third party's package":   {func(m *Manifest) { m.Image = Image{Kind: api.PluginImagePackage} }, "otlp_query"},
		"no such endpoint":          {func(m *Manifest) { m.OTLPQuery.Store = "nothing" }, "otlp_query/store"},
		"no store":                  {func(m *Manifest) { m.OTLPQuery.Store = "" }, "otlp_query/store"},
		"store and forget the same": {func(m *Manifest) { m.OTLPQuery.Forget = "store" }, "otlp_query"},
		"a person may call it": {func(m *Manifest) {
			for i := range m.Endpoints {
				if m.Endpoints[i].Name == "store" {
					m.Endpoints[i].Callers = []string{"daemon", "person"}
				}
			}
		}, "daemon alone"},
		"a GET": {func(m *Manifest) {
			for i := range m.Endpoints {
				if m.Endpoints[i].Name == "store" {
					m.Endpoints[i].Methods = []string{"GET"}
				}
			}
		}, "POST"},
		"another path": {func(m *Manifest) {
			for i := range m.Endpoints {
				if m.Endpoints[i].Name == "forget" {
					m.Endpoints[i].Path = "/v1/other"
				}
			}
		}, "/v1/forget"},
		"reads while stopped without a store": {func(m *Manifest) { m.OTLPQuery = nil }, "reads_while_stopped"},
	} {
		m := withStore()
		c.tweak(&m)
		err := m.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (want %q)", name, err, c.want)
		}
	}
}
