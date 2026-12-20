package e2e

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"go.starlark.net/starlark"
)

// otlpPaths is implemented by a target whose daemon takes the requests of "applications in a machine" from a folder (the fake target).
type otlpPaths interface {
	// OTLPDir is the folder the fake engine takes requests from (fakeengine.OTLPDirEnv).
	OTLPDir() string
}

var otlpDropSeq atomic.Int64

func otlpBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "fake_otlp_send", Usage: `fake_otlp_send(env, machine, signal, body, json=True, hex=False)`, CanFail: true,
			Doc: "Plays an application in a machine that sends one OTLP/HTTP request to the guest agent's receiver (127.0.0.1:4318): signal is \"logs\", \"traces\" or \"metrics\", body the bytes of the request (with hex=True, body is their hex, for bytes that are no text: the daemon must pass on whatever the guest sends, unread), json says whether it is OTLP/JSON or OTLP/protobuf. Returns {ok, result}: ok is False, and result says why, when nothing listens in the machine (its telemetry is off or has no destination, or it does not run), as a refused connection would. The fake target only: the fake engine takes the request from a folder and hands it to the router of the daemon, as the real engine does with what the agent sent over its stream.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, signal, body string
				isJSON, isHex := true, false
				if err := starlark.UnpackArgs("fake_otlp_send", args, kwargs, "env", &env, "machine", &machine, "signal", &signal, "body", &body, "json?", &isJSON, "hex?", &isHex); err != nil {
					return nil, err
				}
				op, ok := s.target.(otlpPaths)
				if !ok {
					return nil, errors.New("only the fake target takes the requests of an application in a machine from a folder (the other targets have a real receiver: send with curl in the machine)")
				}
				raw := []byte(body)
				if isHex {
					var err error
					if raw, err = hex.DecodeString(strings.TrimSpace(body)); err != nil {
						return nil, fmt.Errorf("body is not hex: %w", err)
					}
				}
				return dropAndWait(s, op, map[string]any{"env": env, "machine": machine, "signal": signal, "json": isJSON, "body": base64.StdEncoding.EncodeToString(raw)})
			}},
	}
}

// dropAndWait puts one drop in the folder the fake engine takes requests from and waits for what it says of it.
func dropAndWait(s *Session, op otlpPaths, payload map[string]any) (starlark.Value, error) {
	drop, _ := json.Marshal(payload)
	dir := op.OTLPDir()
	id := fmt.Sprintf("%s/%d-%d", dir, time.Now().UnixNano(), otlpDropSeq.Add(1))
	if err := s.writeHostFile(id+".req.tmp", string(drop), "644"); err != nil {
		return nil, err
	}
	if _, err := s.target.RunHost(s.ctx, "mv "+shQuote(id+".req.tmp")+" "+shQuote(id+".req")); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		res, err := s.target.RunHost(s.ctx, "cat "+shQuote(id+".res")+" 2>/dev/null && rm -f "+shQuote(id+".res"))
		if err == nil && res.Code == 0 {
			r := strings.TrimSpace(res.Output)
			return dictOf("ok", r == "ok", "result", r), nil
		}
		select {
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil, errors.New("the fake engine did not take the request (is the daemon the fake one?)")
}

func obiBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "fake_obi_send", Usage: `fake_obi_send(env, machine, signal, body, json=True, hex=False)`, CanFail: true,
			Doc: "Plays OBI (OpenTelemetry eBPF Instrumentation) exporting one OTLP/HTTP request for a machine whose eBPF tracing is on: signal is \"traces\" or \"metrics\", body the bytes of the request (with hex=True, body is their hex). In a container the request comes to the daemon's loopback listener with the machine's token, in a virtual machine through the guest agent's receiver; either way the daemon passes it on unread, stamped with the machine the channel belongs to, whatever the body says. Returns {ok, result}: ok is False, and result says why, when OBI does not trace the machine (the switch is off, telemetry is off, it is not running or it is unsupported). The fake target only: the fake engine takes the request from a folder.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, signal, body string
				isJSON, isHex := true, false
				if err := starlark.UnpackArgs("fake_obi_send", args, kwargs, "env", &env, "machine", &machine, "signal", &signal, "body", &body, "json?", &isJSON, "hex?", &isHex); err != nil {
					return nil, err
				}
				op, ok := s.target.(otlpPaths)
				if !ok {
					return nil, errors.New("only the fake target takes OBI's exports from a folder (the other targets run the real OBI)")
				}
				raw := []byte(body)
				if isHex {
					var err error
					if raw, err = hex.DecodeString(strings.TrimSpace(body)); err != nil {
						return nil, fmt.Errorf("body is not hex: %w", err)
					}
				}
				return dropAndWait(s, op, map[string]any{"op": "obi_send", "env": env, "machine": machine, "signal": signal, "json": isJSON, "body": base64.StdEncoding.EncodeToString(raw)})
			}},
		{Name: "fake_obi_installed", Usage: `fake_obi_installed(installed)`,
			Doc: "Says whether the optional package wei-obi is installed on the computer the fake daemon pretends to be: it is, until this says it is not, and then turning eBPF tracing on is refused with 409 and the code obi_not_installed, the message naming the package. The fake target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var installed bool
				if err := starlark.UnpackArgs("fake_obi_installed", args, kwargs, "installed", &installed); err != nil {
					return nil, err
				}
				op, ok := s.target.(otlpPaths)
				if !ok {
					return nil, errors.New("only the fake target can be told what is installed")
				}
				reason := "yes"
				if !installed {
					reason = "no"
				}
				return dropAndWait(s, op, map[string]any{"op": "obi_installed", "reason": reason})
			}},
		{Name: "fake_obi_unsupported", Usage: `fake_obi_unsupported(env, machine, reason)`,
			Doc: "Makes the fake engine say that OBI can't run for the machine, with this reason (an old kernel, no BTF); an empty reason takes it back. The fake target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, reason string
				if err := starlark.UnpackArgs("fake_obi_unsupported", args, kwargs, "env", &env, "machine", &machine, "reason", &reason); err != nil {
					return nil, err
				}
				op, ok := s.target.(otlpPaths)
				if !ok {
					return nil, errors.New("only the fake target can be told what OBI can do")
				}
				return dropAndWait(s, op, map[string]any{"op": "obi_unsupported", "env": env, "machine": machine, "reason": reason})
			}},
	}
}
