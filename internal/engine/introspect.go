package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
)

// IntrospectMachine is a machine as the introspection service sees it.
type IntrospectMachine struct {
	Env, Machine string
	// ID names the instance: it changes when the machine is made again under the same name, which ends what was granted by
	// connection (the grants stay with the name).
	ID      string
	Running bool
	// User is the machine's normal user, whose AI agent the endpoint is for; empty until the machine has finished its setup.
	User string
	// Spec is what the machine's Vagrantfile says of introspection (nil: nothing).
	Spec *api.IntrospectionSpec
}

// Introspecter is what the introspection service (internal/introspect) needs of an engine: the machines and what their specs ask,
// and the relay of a running machine through which the machine's AI agent reaches the daemon.
type Introspecter interface {
	// IntrospectMachines lists the machines that are ours.
	IntrospectMachines(ctx context.Context) ([]IntrospectMachine, error)
	Relayer
}
