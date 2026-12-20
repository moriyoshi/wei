package engine

import (
	"context"

	"github.com/moriyoshi/wei/api"
)

// ConsoleSignIn is what an engine does about the automatic console sign-in of Windows machines (api/signin.go).
// The REST layer answers 501 for an engine without it. Nothing else holds the password: not the machine's view,
// not an operation, not an event, and no MCP tool calls these methods.
type ConsoleSignIn interface {
	// SignInPassword gives the user and the password that `up` set. Conflict with api.CodeNoSignIn when the
	// machine has none (not a Windows machine, or none was set), NotFound for an unknown machine.
	SignInPassword(ctx context.Context, env, machine string) (api.SignInPassword, error)
	// ResetSignIn makes a new password, sets it on the user whatever the user has now, and turns automatic
	// sign-in on. Conflict unless the machine is a running Windows machine that no operation is working on.
	ResetSignIn(ctx context.Context, env, machine string) (api.ConsoleSignIn, error)
}
