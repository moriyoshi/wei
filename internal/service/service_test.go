package service

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
)

type recorder struct {
	name string
	mu   sync.Mutex
	got  []string
	boom bool
}

func (r *recorder) Name() string { return r.name }
func (r *recorder) note(s string) {
	r.mu.Lock()
	r.got = append(r.got, s)
	r.mu.Unlock()
	if r.boom {
		panic("a feature's bug")
	}
}
func (r *recorder) SyncSpec(_ context.Context, env string, spec *api.EnvironmentSpec) {
	r.note("sync " + env)
}
func (r *recorder) MachineGone(env, machine string) { r.note("machine " + env + "/" + machine) }
func (r *recorder) EnvironmentGone(env string)      { r.note("env " + env) }

func TestHubTellsEveryServiceInOrder(t *testing.T) {
	h := NewHub(nil)
	a, b := &recorder{name: "a"}, &recorder{name: "b"}
	h.Add(a)
	h.Add(nil)
	h.Add(b)
	h.SyncSpec(context.Background(), "shop", &api.EnvironmentSpec{})
	h.MachineGone("shop", "web")
	h.EnvironmentGone("shop")
	want := []string{"sync shop", "machine shop/web", "env shop"}
	if !reflect.DeepEqual(a.got, want) || !reflect.DeepEqual(b.got, want) {
		t.Errorf("a %v, b %v", a.got, b.got)
	}
	if got := h.Names(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("%v", got)
	}
}

func TestOneServicesPanicDoesNotStopTheOthersOrTheCaller(t *testing.T) {
	h := NewHub(nil)
	a, b := &recorder{name: "a", boom: true}, &recorder{name: "b"}
	h.Add(a)
	h.Add(b)
	h.EnvironmentGone("shop")
	if len(b.got) != 1 {
		t.Errorf("b was not told: %v", b.got)
	}
}

func TestANilHubAndANilSpecDoNothing(t *testing.T) {
	var h *Hub
	h.Add(&recorder{})
	h.SyncSpec(context.Background(), "x", &api.EnvironmentSpec{})
	h.MachineGone("x", "y")
	h.EnvironmentGone("x")
	r := &recorder{name: "r"}
	h2 := NewHub(nil)
	h2.Add(r)
	h2.SyncSpec(context.Background(), "x", nil)
	if len(r.got) != 0 {
		t.Errorf("%v", r.got)
	}
}

type onlyNames struct{ Nop }

func (onlyNames) Name() string { return "only-names" }

func TestNopLetsAFeatureImplementOnlyWhatItKeeps(t *testing.T) {
	h := NewHub(nil)
	h.Add(onlyNames{})
	h.SyncSpec(context.Background(), "x", &api.EnvironmentSpec{})
	h.MachineGone("x", "y")
	h.EnvironmentGone("x")
}
