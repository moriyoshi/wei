// Package service is the contract between the daemon and the features that keep something of their own for environments and machines
// (egress, ssh-agent, introspection, volumes, and the plugins; .agents/docs/design/plugins.md, "The service contract").
//
// It asks three things of a feature, the three the daemon can tell it about, and nothing about how the feature works inside:
//
//   - SyncSpec: an environment's spec was accepted (or is being replayed at start): bring what you keep for it in line with what it says.
//     It is idempotent: the same spec twice changes nothing the second time.
//   - MachineGone: a machine was destroyed: drop what is tied to this instance (connections, pending questions) and what a person decided
//     about the machine (grants, policies): a machine made again under the name starts as a new one. What a feature keeps instead has to be
//     said by its design, with a test (volumes can be kept on request; the Vagrantfile's own policy is the spec's, not a decision).
//   - EnvironmentGone: the environment was deleted: drop everything of it. What a person asked to keep (volumes) is the feature's to keep.
//
// The Hub fans the calls out. A feature that has nothing to do on one of them says so with the embedded Nop.
package service

import (
	"context"
	"log/slog"
	"sync"

	"github.com/moriyoshi/wei/api"
)

// Service is what a feature implements.
type Service interface {
	// Name is the feature's name in logs ("egress", "introspection", a plugin's name).
	Name() string
	// SyncSpec is told the spec of env that was accepted. The spec is read-only.
	SyncSpec(ctx context.Context, env string, spec *api.EnvironmentSpec)
	// MachineGone is told that env's machine was destroyed.
	MachineGone(env, machine string)
	// EnvironmentGone is told that env was deleted.
	EnvironmentGone(env string)
}

// Nop does nothing for each call; embed it to implement only what a feature keeps something for.
type Nop struct{}

func (Nop) SyncSpec(context.Context, string, *api.EnvironmentSpec) {}
func (Nop) MachineGone(string, string)                             {}
func (Nop) EnvironmentGone(string)                                 {}

// Hub holds the services and tells all of them. It is safe for concurrent use, and a service that is added later is told what comes after.
type Hub struct {
	log *slog.Logger

	mu       sync.Mutex
	services []Service
}

// NewHub makes an empty hub.
func NewHub(log *slog.Logger) *Hub {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Hub{log: log}
}

// Add registers a service. A nil service is ignored (a feature the daemon runs without).
func (h *Hub) Add(s Service) {
	if h == nil || s == nil {
		return
	}
	h.mu.Lock()
	h.services = append(h.services, s)
	h.mu.Unlock()
}

// Names lists the registered services, in the order they were added.
func (h *Hub) Names() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.services))
	for i, s := range h.services {
		out[i] = s.Name()
	}
	return out
}

func (h *Hub) all() []Service {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Service(nil), h.services...)
}

// each runs f on every service. A service that panics is logged and does not stop the others or the caller: one feature's bug is not the
// daemon's.
func (h *Hub) each(what string, f func(Service)) {
	for _, s := range h.all() {
		func() {
			defer func() {
				if r := recover(); r != nil {
					h.log.Error("a service failed", "service", s.Name(), "call", what, "panic", r)
				}
			}()
			f(s)
		}()
	}
}

// SyncSpec tells every service that env's spec was accepted. A nil hub does nothing.
func (h *Hub) SyncSpec(ctx context.Context, env string, spec *api.EnvironmentSpec) {
	if h == nil || spec == nil {
		return
	}
	h.each("SyncSpec", func(s Service) { s.SyncSpec(ctx, env, spec) })
}

// MachineGone tells every service that a machine was destroyed. A nil hub does nothing.
func (h *Hub) MachineGone(env, machine string) {
	if h == nil {
		return
	}
	h.each("MachineGone", func(s Service) { s.MachineGone(env, machine) })
}

// EnvironmentGone tells every service that an environment was deleted. A nil hub does nothing.
func (h *Hub) EnvironmentGone(env string) {
	if h == nil {
		return
	}
	h.each("EnvironmentGone", func(s Service) { s.EnvironmentGone(env) })
}
