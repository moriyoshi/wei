package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.starlark.net/starlark"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// The introspection scenarios (docs/introspection.md): the AI agent inside a machine uses `wei-agent mcp`, which talks to the daemon
// through the machine's guest agent. The scenario plays that AI agent: on a real target it runs `wei-agent mcp` in the machine (through
// Incus, as root: the socket is the machine's user's, and root may use it too); on the fake target the machine's guest agent is the real
// one in the daemon's process, and `wei-agent mcp` runs here, in this process, against the socket that guest agent made.

// mcpPaths is implemented by a target that has its own place for the sockets of machines' endpoints (the fake target).
type mcpPaths interface {
	// MCPDir is the folder in which the fake engine says where each machine's MCP socket is ("<env>.<machine>").
	MCPDir() string
}

// mcpExchange sends the calls, in this order and without waiting for the answers, to `wei-agent mcp` of the machine after an
// initialize, and returns what came back, in the same order.
func (s *Session) mcpExchange(env, machine string, calls []any, timeout time.Duration) (starlark.Value, error) {
	var in bytes.Buffer
	msg := func(m map[string]any) {
		m["jsonrpc"] = "2.0"
		b, _ := json.Marshal(m)
		in.Write(b)
		in.WriteByte('\n')
	}
	msg(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "wei-e2e", "version": "0"}}})
	msg(map[string]any{"method": "notifications/initialized"})
	for i, c := range calls {
		cm, ok := c.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("call %d is not a dict", i+1)
		}
		m := map[string]any{"id": i + 2}
		switch {
		case cm["tool"] != nil:
			args := cm["arguments"]
			if args == nil {
				args = map[string]any{}
			}
			m["method"], m["params"] = "tools/call", map[string]any{"name": cm["tool"], "arguments": args}
		case cm["method"] != nil:
			m["method"], m["params"] = cm["method"], cm["params"]
			if m["params"] == nil {
				m["params"] = map[string]any{}
			}
		case cm["raw"] != nil:
			// A line sent as it is, for what is not JSON-RPC.
			in.WriteString(fmt.Sprint(cm["raw"]))
			in.WriteByte('\n')
			continue
		default:
			return nil, fmt.Errorf("call %d has neither tool, method nor raw", i+1)
		}
		msg(m)
	}
	var out, errOut string
	if mp, ok := s.target.(mcpPaths); ok {
		sock, err := s.fakeMCPSocket(mp, env, machine)
		if err != nil {
			return nil, err
		}
		var so, se bytes.Buffer
		code := guest.MCPMain([]string{"--socket", sock}, &in, &so, &se, func(string) string { return "" })
		if code != 0 && so.Len() == 0 {
			return nil, fmt.Errorf("wei-agent mcp exited with %d: %s", code, strings.TrimSpace(se.String()))
		}
		out, errOut = so.String(), se.String()
	} else {
		inst, err := s.instanceOf(env, machine)
		if err != nil {
			return nil, err
		}
		script := "incus exec " + shQuote(inst) + " -- " + shQuote(agentapi.InstallPath) + " mcp 2>/dev/null <<'WEI_E2E_MCP_EOF'\n" + in.String() + "WEI_E2E_MCP_EOF\n"
		v, err := s.hostCmd(script, false, timeout+30*time.Second)
		if err != nil {
			return nil, err
		}
		out = dictString(v.(*starlark.Dict), "output")
	}
	replies := map[int]any{}
	var stray []any
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "{") {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) != nil {
			continue
		}
		if id, ok := m["id"].(float64); ok {
			replies[int(id)] = m
		} else {
			stray = append(stray, m)
		}
	}
	list := make([]any, len(calls))
	for i := range calls {
		if r, ok := replies[i+2]; ok {
			list[i] = r
		} else {
			list[i] = map[string]any{"error": map[string]any{"code": 0, "message": "no answer"}}
		}
	}
	res := map[string]any{"init": replies[1], "replies": list, "other": stray, "stderr": errOut}
	if replies[1] == nil {
		return nil, fmt.Errorf("`wei-agent mcp` in %s/%s did not answer initialize: %s", env, machine, clipMiddle(strings.TrimSpace(out+errOut), 600))
	}
	return toStarlark(res)
}

func (s *Session) fakeMCPSocket(mp mcpPaths, env, machine string) (string, error) {
	f := filepath.Join(mp.MCPDir(), env+"."+machine)
	b, err := os.ReadFile(f)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("the endpoint of %s/%s is not up (no socket named in %s): turn it on and wait for its state to be connected", env, machine, f)
		}
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func introspectBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "mcp_exchange", Usage: "mcp_exchange(env, machine, calls, timeout=60)", API: true, CanFail: true,
			Doc: "Plays the AI agent inside a machine: runs `wei-agent mcp` of the machine (in the machine, through Incus, on a real target; here, against the machine's real socket, on the fake target), sends `initialize` and then the calls, one after the other without waiting for answers, and returns {init, replies, other, stderr}. `calls` is a list of {\"method\": \"tools/list\"}, {\"tool\": name, \"arguments\": {...}} (a tools/call) or {\"raw\": line} (a line sent as it is). `replies` has the JSON-RPC answer of each call, in the same order ({result} or {error}); a call without an answer has an error with the message \"no answer\". The calls run at the same time, and what is not answered within about ten seconds after the last is lost: a scenario that needs a handle first (a terminal's) makes one exchange per step. The endpoint must be up: turn it on (PUT .../introspection {\"enabled\": true}) and wait until its state is connected.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				var calls starlark.Value
				timeout := number(60)
				if err := starlark.UnpackArgs("mcp_exchange", args, kwargs, "env", &env, "machine", &machine, "calls", &calls, "timeout?", &timeout); err != nil {
					return nil, err
				}
				g, err := fromStarlark(calls)
				if err != nil {
					return nil, err
				}
				list, ok := g.([]any)
				if !ok {
					return nil, errors.New("calls is not a list")
				}
				v, err := s.mcpExchange(env, machine, list, time.Duration(float64(timeout)*float64(time.Second)))
				if err != nil {
					return nil, err
				}
				return v, nil
			}},
	}
}
