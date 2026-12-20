package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/internal/machine"
)

func hostResult(r HostResult) *starlark.Dict {
	return dictOf("code", r.Code, "output", r.Output)
}

// hostCmd runs a script on the target host and applies the check rule.
func (s *Session) hostCmd(script string, check bool, timeout time.Duration) (starlark.Value, error) {
	ctx := s.ctx
	if timeout > 0 {
		var cancel func()
		ctx, cancel = ctxTimeout(s.ctx, timeout)
		defer cancel()
	}
	res, err := s.target.RunHost(ctx, script)
	if err != nil {
		return nil, fmt.Errorf("%s\n%w\n%s", clipMiddle(script, 300), err, clipMiddle(strings.TrimSpace(res.Output), 1500))
	}
	if check && res.Code != 0 {
		return nil, &failure{Msg: fmt.Sprintf("exit status %d: %s\n%s", res.Code, clipMiddle(script, 300), clipMiddle(strings.TrimSpace(res.Output), 1500)), Value: hostResult(res)}
	}
	return hostResult(res), nil
}

func shJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shQuote(a)
	}
	return strings.Join(q, " ")
}

func hostBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "sh", Usage: "sh(script, check=True, timeout=120)", CanFail: true,
			Doc: "Runs a bash script on the machine the daemon runs on (stdin closed, INCUS_SOCKET set) and returns {code, output}, output being stdout and stderr together. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var script string
				check := true
				timeout := number(120)
				if err := starlark.UnpackArgs("sh", args, kwargs, "script", &script, "check?", &check, "timeout?", &timeout); err != nil {
					return nil, err
				}
				return s.hostCmd(script, check, time.Duration(float64(timeout)*float64(time.Second)))
			}},
		{Name: "incus", Usage: "incus(*args, check=True, timeout=180)", Needs: CapIncus, CanFail: true,
			Doc: "Runs the incus command-line client with the arguments, as given (no shell quoting needed), and returns {code, output}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "check", "timeout")
				if len(rest) > 0 {
					return nil, errors.New("incus takes only positional arguments, then check= and timeout=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				timeout := 180 * time.Second
				if v, ok := mine["timeout"]; ok {
					f, _ := starlark.AsFloat(v)
					timeout = time.Duration(f * float64(time.Second))
				}
				return s.hostCmd("incus "+shJoin(list)+" </dev/null", boolOr(mine, "check", true), timeout)
			}},
		{Name: "incus_query", Usage: `incus_query(path, method="GET", data=None)`, Needs: CapIncus, CanFail: true,
			Doc: "Calls Incus's own REST API through `incus query` and returns the reply's metadata as a value (None when it is empty). `data` is sent as the JSON body.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var path, method string
				var data starlark.Value = starlark.None
				if err := starlark.UnpackArgs("incus_query", args, kwargs, "path", &path, "method?", &method, "data?", &data); err != nil {
					return nil, err
				}
				return s.incusQuery(path, method, data)
			}},
		{Name: "os_api", Usage: `os_api(path, method="GET", data=None)`, Needs: CapOSAPI, CanFail: true,
			Doc: "Calls the IncusOS-compatible API through incusd: `incus query /os<path>`, so os_api(\"/1.0/system/network\") asks for /os/1.0/system/network. Returns the metadata.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var path, method string
				var data starlark.Value = starlark.None
				if err := starlark.UnpackArgs("os_api", args, kwargs, "path", &path, "method?", &method, "data?", &data); err != nil {
					return nil, err
				}
				if !strings.HasPrefix(path, "/") {
					return nil, errors.New("the path starts with /, for example /1.0/system/network")
				}
				return s.incusQuery("/os"+path, method, data)
			}},
		{Name: "leftovers", Usage: "leftovers()", Needs: CapIncus,
			Doc: "What a snapshot operation leaves on an instance only when its cleanup failed: temporary snapshots (provision-tmp-*, never listed by the API) and pause marks (user.wei.paused). A list of strings, empty when there are none. The end of every scenario checks it, before the machines are destroyed, and fails the scenario if something stays for 20 s.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("leftovers", args, kwargs); err != nil {
					return nil, err
				}
				left, err := Transients(s.ctx, s.target)
				if err != nil {
					return nil, err
				}
				return goToStarlark(append([]string{}, left...))
			}},
		{Name: "incus_objects", Usage: "incus_objects(*paths)", Needs: CapIncus, CanFail: true,
			Doc: "Incus API objects by path, as a dict path -> object, with the fields that change by themselves (used_by, status, last_used_at) removed, for comparing before and after.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				paths, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				out := starlark.NewDict(len(paths))
				for _, p := range paths {
					v, err := s.incusQuery(p, "", starlark.None)
					if err != nil {
						return nil, err
					}
					g, err := fromStarlark(v)
					if err != nil {
						return nil, err
					}
					sv, err := toStarlark(stripVolatile(g))
					if err != nil {
						return nil, err
					}
					_ = out.SetKey(starlark.String(p), sv)
				}
				return out, nil
			}},
		{Name: "bridge_name", Usage: `bridge_name("192.168.60.0/24")`,
			Doc: "The name the daemon gives the managed bridge of a private network's subnet.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var cidr string
				if err := starlark.UnpackArgs("bridge_name", args, kwargs, "subnet", &cidr); err != nil {
					return nil, err
				}
				p, err := netip.ParsePrefix(cidr)
				if err != nil {
					return nil, err
				}
				return starlark.String(machine.BridgeName(p)), nil
			}},
		{Name: "instance", Usage: "instance(env, machine)", API: true, CanFail: true,
			Doc: "The name of the Incus instance behind a machine.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("instance", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				n, err := s.instanceOf(env, machine)
				return starlark.String(n), err
			}},
		{Name: "guest_exec", Usage: "guest_exec(env, machine, script, check=True, timeout=180)", Needs: CapIncus, API: true, CanFail: true,
			Doc: "Runs a shell script inside the machine as root, through Incus (not through the agent: the machine is looked at from outside, the way the daemon does not), and returns {code, output}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, script string
				check := true
				timeout := number(180)
				if err := starlark.UnpackArgs("guest_exec", args, kwargs, "env", &env, "machine", &machine, "script", &script, "check?", &check, "timeout?", &timeout); err != nil {
					return nil, err
				}
				inst, err := s.instanceOf(env, machine)
				if err != nil {
					return nil, err
				}
				return s.hostCmd("incus exec "+shQuote(inst)+" -- sh -c "+shQuote(script)+" </dev/null", check, time.Duration(float64(timeout)*float64(time.Second)))
			}},
	}
}

func (s *Session) instanceOf(env, machine string) (string, error) {
	ac, err := s.cl()
	if err != nil {
		return "", err
	}
	m, err := ac.c.GetMachine(s.ctx, env, machine)
	if err != nil {
		return "", apiErr(err)
	}
	if m.Instance == "" {
		return "", fmt.Errorf("machine %s has no instance (state %s)", machine, m.State)
	}
	return m.Instance, nil
}

func (s *Session) incusQuery(path, method string, data starlark.Value) (starlark.Value, error) {
	args := []string{"query"}
	if method != "" && method != "GET" {
		args = append(args, "--request", method)
	}
	if data != starlark.None {
		g, err := fromStarlark(data)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(g)
		args = append(args, "--data", string(b))
	}
	args = append(args, path)
	res, err := s.hostCmd("incus "+shJoin(args)+" </dev/null", true, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	out := strings.TrimSpace(dictString(res.(*starlark.Dict), "output"))
	if out == "" {
		return starlark.None, nil
	}
	v, err := jsonToStarlark([]byte(out))
	if err != nil {
		return nil, fmt.Errorf("incus query %s did not answer JSON: %w\n%s", path, err, clipMiddle(out, 500))
	}
	return v, nil
}

func stringArgs(args starlark.Tuple) ([]string, error) {
	out := make([]string, len(args))
	for i, a := range args {
		str, ok := starlark.AsString(a)
		if !ok {
			return nil, fmt.Errorf("argument %d is a %s, not a string", i+1, a.Type())
		}
		out[i] = str
	}
	return out, nil
}

// stripVolatile removes what changes without anyone changing the object.
func stripVolatile(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			if k == "used_by" || k == "status" || k == "status_code" || k == "last_used_at" {
				delete(x, k)
				continue
			}
			x[k] = stripVolatile(x[k])
		}
	case []any:
		for i := range x {
			x[i] = stripVolatile(x[i])
		}
	}
	return v
}
