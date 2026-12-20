// Package mcpauth says who is calling the MCP endpoint and what they may do:
// the Caller that every tool call carries, and the tokens that identify
// callers on the web listener.
//
// A Caller is not specific to terminals. The screen tools and the scripts that
// come later check the same Caller: a script runs with its caller's
// permissions, never with more.
package mcpauth

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/moriyoshi/wei/api"
)

// Caller is one authenticated user of the MCP endpoint.
type Caller struct {
	// Owner names the caller for the things it owns (terminal sessions, later
	// screens and scripts): "token:ID" for a token, "uid:N" for a process on
	// the Unix socket. It is stable, so a client that restarts finds its
	// sessions again, and it is never a secret.
	Owner string
	// Name is for people: the token's name, or the user's number.
	Name string
	// Allow is the kinds of tool the caller may use.
	Allow []api.MCPAllow
	// Environments the caller may use; AllEnvironments overrides it.
	Environments    []string
	AllEnvironments bool
}

// Socket is the caller of a process on the Unix socket, whose file
// permissions are what authorise it: it may use everything that is supported.
func Socket(uid int) Caller {
	return Caller{
		Owner: "uid:" + strconv.Itoa(uid), Name: "uid " + strconv.Itoa(uid),
		Allow: []api.MCPAllow{api.AllowTerminal, api.AllowScreen, api.AllowObserve}, AllEnvironments: true,
	}
}

// ErrNotAllowed is wrapped by the errors Check returns, whose text says what
// the caller may do instead.
var ErrNotAllowed = errors.New("not allowed")

// Check says whether the caller may use a kind of tool in an environment.
func (c Caller) Check(kind api.MCPAllow, env string) error {
	if !slices.Contains(c.Allow, kind) {
		return fmt.Errorf("%w: this client may not use %s tools (it may use: %s)", ErrNotAllowed, kind, joinAllow(c.Allow))
	}
	if env != "" && !c.MayUseEnvironment(env) {
		return fmt.Errorf("%w: this client may not use environment %q; machines_list shows the environments it may use", ErrNotAllowed, env)
	}
	return nil
}

// MayUseEnvironment says whether env is one of the caller's.
func (c Caller) MayUseEnvironment(env string) bool {
	return c.AllEnvironments || slices.Contains(c.Environments, env)
}

func joinAllow(a []api.MCPAllow) string {
	if len(a) == 0 {
		return "nothing"
	}
	s := ""
	for i, k := range a {
		if i > 0 {
			s += ", "
		}
		s += string(k)
	}
	return s
}
