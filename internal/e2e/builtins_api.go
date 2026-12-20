package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// cl returns the client the current builtin should use.
func (s *Session) cl() (*apiClient, error) { return s.api(s.useClient) }

// statusOf digs an HTTP status out of an error.
func statusOf(err error) int {
	var ce *client.Error
	if errors.As(err, &ce) {
		return ce.StatusCode
	}
	var f *failure
	if errors.As(err, &f) {
		return f.Status
	}
	return 0
}

// apiErr makes a client error into a failure carrying the server's details.
func apiErr(err error) error {
	if err == nil {
		return nil
	}
	var ce *client.Error
	if !errors.As(err, &ce) {
		return err
	}
	d := starlark.NewDict(4)
	fields := make([]starlark.Value, 0, len(ce.Fields))
	for _, f := range ce.Fields {
		fields = append(fields, dictOf("pointer", f.Pointer, "reason", f.Reason))
	}
	_ = d.SetKey(starlark.String("fields"), starlark.NewList(fields))
	_ = d.SetKey(starlark.String("busy_operation"), starlark.String(ce.Operation))
	_ = d.SetKey(starlark.String("message"), starlark.String(ce.Message))
	_ = d.SetKey(starlark.String("code"), starlark.String(ce.Code))
	if ce.Received != nil {
		_ = d.SetKey(starlark.String("received"), starlark.MakeInt64(*ce.Received))
	}
	return &failure{Msg: err.Error(), Status: ce.StatusCode, Value: d}
}

// requestKw splits keyword arguments into the ones the builtin itself reads
// and the rest, which are fields of the request body.
func requestKw(kwargs []starlark.Tuple, own ...string) (map[string]starlark.Value, map[string]any, error) {
	mine := map[string]starlark.Value{}
	body := map[string]any{}
	for _, kv := range kwargs {
		k := string(kv[0].(starlark.String))
		isOwn := false
		for _, o := range own {
			if o == k {
				isOwn = true
			}
		}
		if isOwn {
			mine[k] = kv[1]
			continue
		}
		g, err := fromStarlark(kv[1])
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", k, err)
		}
		body[k] = g
	}
	return mine, body, nil
}

func decodeInto(body map[string]any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func boolOr(m map[string]starlark.Value, k string, def bool) bool {
	if v, ok := m[k]; ok {
		return bool(v.Truth())
	}
	return def
}

func apiBuiltins() []builtinDef {
	lifecycle := func(name, doc string, start func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error)) builtinDef {
		return builtinDef{Name: name, Usage: name + "(env, wait=True, **request)", CanFail: true, API: true,
			Doc: doc + " The keyword arguments are the fields of the request body (machines, provision, only, parallel, force, ...). With wait=True (the default) it follows the operation to its end and returns it, as a dict with status, error, events, output, steps and ok; an operation that does not succeed fails the scenario (or is returned, with failed=True, under expect_fail). With wait=False it returns as soon as the operation has started.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 1 {
					return nil, fmt.Errorf("%s takes the environment name as its one positional argument", name)
				}
				env, ok := starlark.AsString(args[0])
				if !ok {
					return nil, fmt.Errorf("the environment must be a string (the name env_put returned)")
				}
				mine, body, err := requestKw(kwargs, "wait")
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := start(s.ctx, ac.c, env, body)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}}
	}
	// namedLifecycle is lifecycle for the environment snapshot calls, which
	// also take the snapshot's name as the second positional argument.
	namedLifecycle := func(name, doc string, start func(ctx context.Context, c *client.Client, env, snap string, body map[string]any) (*client.Operation, error)) builtinDef {
		return builtinDef{Name: name, Usage: name + "(env, name, wait=True, **request)", CanFail: true, API: true,
			Doc: doc + " With wait=True (the default) it follows the operation to its end and returns it as a dict (status, error, events, output, steps, ok, ...); one that does not succeed fails the scenario, or is returned with failed=True under expect_fail. With wait=False it returns as soon as the operation has started.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 2 {
					return nil, fmt.Errorf("%s takes the environment and the snapshot name as its two positional arguments", name)
				}
				env, ok1 := starlark.AsString(args[0])
				snap, ok2 := starlark.AsString(args[1])
				if !ok1 || !ok2 {
					return nil, fmt.Errorf("%s: the environment and the snapshot name must be strings", name)
				}
				mine, body, err := requestKw(kwargs, "wait")
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := start(s.ctx, ac.c, env, snap, body)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}}
	}
	return []builtinDef{
		{Name: "server", Usage: "server()", API: true, CanFail: true, Doc: "GET / : version, features and host facts.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.Server(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "env_put", Usage: `env_put(machines, name="", project="", owner=None, host_steps=None, update=None, plugins=None, gossip=None)`, API: true, CanFail: true,
			Doc: "Stores an environment: the equivalent of what the CLI sends after reading a Vagrantfile. `machines` is a list of machine dicts (see lib/spec.star for helpers). The name is made unique (it starts with e2e- and carries the run id), the project folder defaults to a temp_dir(), and the environment is destroyed and forgotten when the scenario ends. Returns {name, project, owner, machines}; pass the returned dict's name to the other builtins. update=env (a dict env_put returned) puts a new spec under the same name, project and owner. plugins=[names or {name, sha256, url}] is what a Vagrantfile's `config.wei.plugins` says: proposals for a person (a third-party package by the digest of its file), never turned on, installed or fetched by the spec. gossip=[remote dicts] is what `config.wei.gossip.remotes` says (name, url, fetch, push): proposals that a person confirms, with no credential and nothing in force until then.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var machines starlark.Value
				var name, project string
				var owner, steps starlark.Value = starlark.None, starlark.None
				var update *starlark.Dict
				var plugins, gossip starlark.Value = starlark.None, starlark.None
				if err := starlark.UnpackArgs("env_put", args, kwargs, "machines", &machines, "name?", &name, "project?", &project, "owner?", &owner, "host_steps?", &steps, "update?", &update, "plugins?", &plugins, "gossip?", &gossip); err != nil {
					return nil, err
				}
				if update != nil {
					name, project = dictString(update, "name"), dictString(update, "project")
					if name == "" || project == "" {
						return nil, errors.New("update must be a dict that env_put returned")
					}
					owner = dictGet2(update, "owner")
					if owner == nil {
						owner = starlark.None
					}
				}
				ms, err := fromStarlark(machines)
				if err != nil {
					return nil, err
				}
				if _, ok := ms.([]any); !ok {
					return nil, errors.New("machines must be a list of machine dicts")
				}
				if project == "" {
					if project, err = s.tmp.mkdir(tempBase(), "proj"); err != nil {
						return nil, err
					}
					if os.Geteuid() == 0 {
						_ = os.Chown(project, 1000, 1000)
					}
				}
				uid, gid := os.Getuid(), os.Getgid()
				if os.Geteuid() == 0 {
					uid, gid = 1000, 1000
				}
				ownerMap := map[string]any{"uid": uid, "gid": gid}
				if owner != starlark.None {
					o, err := fromStarlark(owner)
					if err != nil {
						return nil, err
					}
					om, ok := o.(map[string]any)
					if !ok {
						return nil, errors.New("owner must be a dict with uid and gid")
					}
					ownerMap = om
				}
				body := map[string]any{"project_path": project, "owner": ownerMap, "machines": ms}
				if steps != starlark.None {
					hs, err := fromStarlark(steps)
					if err != nil {
						return nil, err
					}
					body["host_steps"] = hs
				}
				if plugins != starlark.None {
					pl, err := fromStarlark(plugins)
					if err != nil {
						return nil, err
					}
					body["plugins"] = pl
				}
				if gossip != starlark.None {
					g, err := fromStarlark(gossip)
					if err != nil {
						return nil, err
					}
					body["gossip"] = map[string]any{"remotes": g}
				}
				var spec api.EnvironmentSpec
				if err := decodeInto(body, &spec); err != nil {
					return nil, fmt.Errorf("the spec is not one the API's types can read: %w", err)
				}
				for _, m := range spec.Machines {
					for _, n := range m.Networks {
						if n.Forwarded != nil {
							s.claimPort(n.Forwarded.Host)
						}
					}
				}
				real := s.uniqueName(name)
				if update != nil {
					real = name
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				env, err := ac.c.PutEnvironment(s.ctx, real, spec)
				if err != nil {
					return nil, apiErr(err)
				}
				if update == nil {
					s.trackEnv(real, ac.name)
				}
				return dictOf("name", real, "project", project, "owner", ownerMap, "machines", ms, "environment", jsonAny(env)), nil
			}},
		{Name: "env_get", Usage: "env_get(env)", API: true, CanFail: true, Doc: "GET the environment with its machines' live state.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				if err := starlark.UnpackArgs("env_get", args, kwargs, "env", &env); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.GetEnvironment(s.ctx, env)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "env_spec", Usage: "env_spec(env)", API: true, CanFail: true, Doc: "GET the stored spec as the API returns it: sensitive values are redacted.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				if err := starlark.UnpackArgs("env_spec", args, kwargs, "env", &env); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.GetEnvironmentSpec(s.ctx, env)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "envs", Usage: "envs()", API: true, CanFail: true, Doc: "GET /environments: every environment the daemon knows, not only the scenario's.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.ListEnvironments(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "env_delete", Usage: `env_delete(env, volumes="")`, API: true, CanFail: true, Doc: "DELETE the environment (the daemon refuses while machines exist). `volumes` is \"keep\" or \"delete\": what becomes of its volumes, which the daemon asks for when it has any.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, volumes string
				if err := starlark.UnpackArgs("env_delete", args, kwargs, "env", &env, "volumes?", &volumes); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if volumes != "" {
					return starlark.None, apiErr(ac.c.RemoveEnvironment(s.ctx, env, volumes))
				}
				return starlark.None, apiErr(ac.c.DeleteEnvironment(s.ctx, env))
			}},
		{Name: "status", Usage: `status(env, machine="")`, API: true, CanFail: true, Doc: "The environment (with all machines), or one machine with its live ports, provisioners and agent.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("status", args, kwargs, "env", &env, "machine?", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if machine == "" {
					v, err := ac.c.GetEnvironment(s.ctx, env)
					if err != nil {
						return nil, apiErr(err)
					}
					return goToStarlark(v)
				}
				v, err := ac.c.GetMachine(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "wait_state", Usage: "wait_state(env, machine, state, timeout=120)", API: true, CanFail: true, Doc: "Polls until the machine is in the state (running, poweroff, saved, not_created, error) and returns the machine.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, state string
				timeout := number(120)
				if err := starlark.UnpackArgs("wait_state", args, kwargs, "env", &env, "machine", &machine, "state", &state, "timeout?", &timeout); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
				last := ""
				for {
					m, err := ac.c.GetMachine(s.ctx, env, machine)
					if err == nil {
						if string(m.State) == state {
							return goToStarlark(m)
						}
						last = string(m.State)
						if m.Error != "" {
							last += " (" + m.Error + ")"
						}
					} else {
						last = err.Error()
					}
					if time.Now().After(deadline) {
						return nil, fmt.Errorf("%s/%s is not %s after %vs; it is %s", env, machine, state, float64(timeout), last)
					}
					if err := sleepCtx(s.ctx, 500*time.Millisecond); err != nil {
						return nil, err
					}
				}
			}},
		lifecycle("up", "Creates and starts the machines (and runs provisioners as the request says).",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				req := api.NewProvisioningRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Up(ctx, env, &req)
			}),
		lifecycle("reload", "Halts, applies spec changes and starts again.",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				req := api.NewProvisioningRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Reload(ctx, env, &req)
			}),
		lifecycle("provision", "Runs provisioners on running machines.",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				req := api.NewProvisionRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Provision(ctx, env, &req)
			}),
		lifecycle("halt", "Stops the machines.",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				req := api.NewStoppingRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Halt(ctx, env, &req)
			}),
		lifecycle("destroy", "Deletes the machines (not the environment).",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				req := api.NewStoppingRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Destroy(ctx, env, &req)
			}),
		lifecycle("suspend", "Saves the machines' state and stops them.",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				var req api.SelectionRequest
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Suspend(ctx, env, namesToStrings(req.Machines)...)
			}),
		lifecycle("resume", "Starts suspended machines again.",
			func(ctx context.Context, c *client.Client, env string, body map[string]any) (*client.Operation, error) {
				var req api.SelectionRequest
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.Resume(ctx, env, namesToStrings(req.Machines)...)
			}),
		{Name: "env_snapshots", Usage: "env_snapshots(env)", API: true, CanFail: true,
			Doc: "Lists the environment's snapshots grouped by name: [{name, created_at, complete, machines: [{name, created_at}]}], oldest first. `complete` says every machine that exists has it. Temporary snapshots (provision-tmp-*) are never listed.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				if err := starlark.UnpackArgs("env_snapshots", args, kwargs, "env", &env); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.ListEnvironmentSnapshots(s.ctx, env)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		namedLifecycle("env_snapshot_save", "Saves a snapshot of several machines under one name, all or nothing. The keyword arguments are the request body: machines (default every machine that exists), force (replace same-named snapshots), pause (default True: freeze the running machines while the snapshots are made).",
			func(ctx context.Context, c *client.Client, env, name string, body map[string]any) (*client.Operation, error) {
				req := api.NewEnvSnapshotSaveRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.SaveEnvironmentSnapshot(ctx, env, name, &req)
			}),
		namedLifecycle("env_snapshot_restore", "Stops the machines, restores their snapshot of that name, and starts them. The keyword arguments are the request body: machines (default every machine that exists), start (default True), provision (auto, always, never).",
			func(ctx context.Context, c *client.Client, env, name string, body map[string]any) (*client.Operation, error) {
				req := api.NewEnvSnapshotRestoreRequest()
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				return c.RestoreEnvironmentSnapshot(ctx, env, name, &req)
			}),
		namedLifecycle("env_snapshot_delete", "Deletes the snapshot of that name from every machine that has it.",
			func(ctx context.Context, c *client.Client, env, name string, body map[string]any) (*client.Operation, error) {
				return c.DeleteEnvironmentSnapshot(ctx, env, name)
			}),
		{Name: "ssh_config", Usage: "ssh_config(env, machine)", API: true, CanFail: true, Doc: "GET the machine's ssh-config: host, port, user, host keys, forward_agent; it holds no private key (ssh_key gives it). The daemon refuses unless the machine runs.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("ssh_config", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.SSHConfig(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "ssh_key", Usage: "ssh_key(env, machine)", API: true, CanFail: true, Doc: "GET the machine's ssh-key: {private_key}, the only answer that holds it. The daemon refuses unless the machine runs.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("ssh_key", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.SSHKey(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "snapshots", Usage: "snapshots(env, machine)", API: true, CanFail: true, Doc: "Lists the machine's snapshots.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("snapshots", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.ListSnapshots(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "snapshot_save", Usage: "snapshot_save(env, machine, name, force=False, wait=True)", API: true, CanFail: true, Doc: "Takes a snapshot; returns the operation.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, name string
				var force, wait = false, true
				if err := starlark.UnpackArgs("snapshot_save", args, kwargs, "env", &env, "machine", &machine, "name", &name, "force?", &force, "wait?", &wait); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := ac.c.SaveSnapshot(s.ctx, env, machine, name, force)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, wait)
			}},
		{Name: "snapshot_restore", Usage: `snapshot_restore(env, machine, name, start=True, provision="auto", wait=True)`, API: true, CanFail: true, Doc: "Restores a snapshot; returns the operation.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, name string
				prov := "auto"
				start, wait := true, true
				if err := starlark.UnpackArgs("snapshot_restore", args, kwargs, "env", &env, "machine", &machine, "name", &name, "start?", &start, "provision?", &prov, "wait?", &wait); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				req := api.SnapshotRestoreRequest{Start: start, Provision: api.ProvisionMode(prov)}
				op, err := ac.c.RestoreSnapshot(s.ctx, env, machine, name, &req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, wait)
			}},
		{Name: "snapshot_delete", Usage: "snapshot_delete(env, machine, name, wait=True)", API: true, CanFail: true, Doc: "Deletes a snapshot; returns the operation.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, name string
				wait := true
				if err := starlark.UnpackArgs("snapshot_delete", args, kwargs, "env", &env, "machine", &machine, "name", &name, "wait?", &wait); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := ac.c.DeleteSnapshot(s.ctx, env, machine, name)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, wait)
			}},
		{Name: "boxes", Usage: "boxes()", API: true, CanFail: true, Doc: "Lists the installed boxes.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.ListBoxes(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "catalog_list", Usage: "catalog_list(check_base=False)", API: true, CanFail: true, Doc: "Lists the entries of the catalog of ready-made boxes (GET /box-catalog), each with its versions and, for every version and type, whether the box is built and whether it is outdated. Boxes that the catalog builds while the scenario runs (catalog_build, or an `up` of a machine whose box is `wei/...`) are removed when it ends.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				check := false
				if err := starlark.UnpackArgs("catalog_list", args, kwargs, "check_base?", &check); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				v, err := ac.c.ListBoxCatalog(s.ctx, check)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "catalog_build", Usage: "catalog_build(name, wait=True, **request)", API: true, CanFail: true, Doc: "Builds a box of the catalog (POST /boxes/:create with a `catalog` source; `name` is the entry's, such as \"base\"; fields: version, type, force). A box that is built already is not built again: the operation ends at once and its last step says so. The box is removed when the scenario ends.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 1 {
					return nil, errors.New("catalog_build takes the entry's name as its one positional argument")
				}
				name, _ := starlark.AsString(args[0])
				mine, body, err := requestKw(kwargs, "wait", "force")
				if err != nil {
					return nil, err
				}
				body["name"] = name
				req := api.CatalogBoxCreate{Force: boolOr(mine, "force", false)}
				if err := decodeInto(body, &req.Catalog); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				t0 := time.Now()
				op, err := ac.c.CreateCatalogBox(s.ctx, req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}},
		{Name: "box_add", Usage: "box_add(name, wait=True, **request)", API: true, CanFail: true, Doc: "Adds a box (fields: type, version, url, upload, checksum_sha256, force, suggested_plugins). Boxes the scenario adds are removed when it ends.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var name string
				if len(args) != 1 {
					return nil, errors.New("box_add takes the box name as its one positional argument")
				}
				name, _ = starlark.AsString(args[0])
				mine, body, err := requestKw(kwargs, "wait")
				if err != nil {
					return nil, err
				}
				body["name"] = name
				var req api.BoxAdd
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				t0 := time.Now()
				op, err := ac.c.AddBox(s.ctx, req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}},
		{Name: "box_remove", Usage: "box_remove(id, wait=True)", API: true, CanFail: true, Doc: "Removes a box by id.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var id string
				wait := true
				if err := starlark.UnpackArgs("box_remove", args, kwargs, "id", &id, "wait?", &wait); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := ac.c.RemoveBox(s.ctx, id)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, wait)
			}},
		{Name: "box_launch", Usage: `box_launch(id, label="", env="", wait=True, **request)`, API: true, CanFail: true,
			Doc: "Launches a machine from a box, without a project: POST /boxes/{id}/:launch, which makes an environment with one machine, both named like the environment, and starts its `up`. `id` is a box's id (boxes() lists them). Fields: cpus, memory_mib, disk_gib, forwarded_ports. The environment's name is made unique like env_put's (`label` is a hint); the returned operation's `environment` is that name. `env=` launches under exactly that name instead, to check that a name in use is refused. The environment is destroyed and forgotten when the scenario ends, if it is still there; destroying its machine forgets it at once.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 1 {
					return nil, errors.New("box_launch takes the box's id as its one positional argument")
				}
				id, _ := starlark.AsString(args[0])
				mine, body, err := requestKw(kwargs, "wait", "label", "env")
				if err != nil {
					return nil, err
				}
				real := ""
				if v, ok := mine["env"]; ok {
					real, _ = starlark.AsString(v)
				}
				label := ""
				if v, ok := mine["label"]; ok {
					label, _ = starlark.AsString(v)
				}
				fresh := real == ""
				if fresh {
					real = s.uniqueName(label)
				}
				body["name"] = real
				var req api.BoxLaunch
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				for _, p := range req.ForwardedPorts {
					s.claimPort(p.Host)
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				if fresh {
					s.trackEnv(real, ac.name)
				}
				t0 := time.Now()
				op, err := ac.c.LaunchBox(s.ctx, id, req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}},
		{Name: "machine_add", Usage: "machine_add(env, box, name, wait=True, **request)", API: true, CanFail: true,
			Doc: "Adds a machine to an environment that box_launch made: POST /environments/{env}/:add-machine. `box` is a box's id (boxes() lists them); `name` the new machine's name, used as given (all three are positional). Fields: cpus, memory_mib, disk_gib, forwarded_ports, egress, forward_agent, parameters, plugin_machines. The operation is `up` for that machine alone. A refusal is an error to catch with `can_fail`; the machine stays in the environment when its `up` fails.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 3 {
					return nil, errors.New("machine_add takes the environment, the box's id and the machine's name, in that order")
				}
				env, _ := starlark.AsString(args[0])
				boxID, _ := starlark.AsString(args[1])
				name, _ := starlark.AsString(args[2])
				mine, body, err := requestKw(kwargs, "wait")
				if err != nil {
					return nil, err
				}
				wait := boolOr(mine, "wait", true)
				body["box"], body["name"] = boxID, name
				var req api.MachineAdd
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				for _, p := range req.ForwardedPorts {
					s.claimPort(p.Host)
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := ac.c.AddMachine(s.ctx, env, req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, wait)
			}},
		{Name: "package", Usage: "package(env, machine, box, wait=True, **request)", API: true, CanFail: true,
			Doc: "Turns a machine into a box (fields of the request: live, stop_first, suggested_plugins; a running machine needs live or stop_first). The box is removed when the scenario ends.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 3 {
					return nil, errors.New("package takes env, machine and box as positional arguments")
				}
				env, _ := starlark.AsString(args[0])
				machine, _ := starlark.AsString(args[1])
				box, _ := starlark.AsString(args[2])
				mine, body, err := requestKw(kwargs, "wait")
				if err != nil {
					return nil, err
				}
				body["box"] = box
				var req api.PackageRequest
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				t0 := time.Now()
				op, err := ac.c.PackageRequest(s.ctx, env, machine, req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}},
		{Name: "upload", Usage: `upload(files=None, content=None, path="", content_type="")`, API: true, CanFail: true,
			Doc: "POST /uploads. `files` is a dict of name to content, sent as a tar archive; `content` sends the string as it is; `path` sends a file of the runner. Returns {id, size}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var files *starlark.Dict
				var content starlark.Value = starlark.None
				var path, ctype string
				if err := starlark.UnpackArgs("upload", args, kwargs, "files?", &files, "content?", &content, "path?", &path, "content_type?", &ctype); err != nil {
					return nil, err
				}
				var data []byte
				switch {
				case files != nil:
					var err error
					if data, err = tarOf(files); err != nil {
						return nil, err
					}
					if ctype == "" {
						ctype = "application/x-tar"
					}
				case content != starlark.None:
					str, _ := starlark.AsString(content)
					data = []byte(str)
				case path != "":
					var err error
					if data, err = os.ReadFile(path); err != nil {
						return nil, err
					}
				default:
					return nil, errors.New("upload needs files, content or path")
				}
				if ctype == "" {
					ctype = "application/octet-stream"
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.Upload(s.ctx, bytes.NewReader(data), ctype)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "upload_file", Usage: `upload_file(path, name="")`, API: true, CanFail: true,
			Doc: "Sends a file of the runner to the daemon in pieces (POST /uploads/sessions, then pieces, then :finish), reading it from disk as it goes: for files too large for a string, such as an installation ISO. Returns {id, size}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var path, name string
				if err := starlark.UnpackArgs("upload_file", args, kwargs, "path", &path, "name?", &name); err != nil {
					return nil, err
				}
				f, err := os.Open(path)
				if err != nil {
					return nil, err
				}
				defer f.Close()
				st, err := f.Stat()
				if err != nil || !st.Mode().IsRegular() {
					return nil, fmt.Errorf("%s is not a regular file", path)
				}
				if name == "" {
					name = filepath.Base(path)
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.UploadInPieces(s.ctx, f, st.Size(), name, "", nil, nil)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "upload_session", Usage: `upload_session(size, name="")`, API: true, CanFail: true,
			Doc: "POST /uploads/sessions: starts an upload in pieces of a file of `size` bytes. Returns {id, size, received, piece_max, name, expires_at}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var size int64
				var name string
				if err := starlark.UnpackArgs("upload_session", args, kwargs, "size", &size, "name?", &name); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.CreateUploadSession(s.ctx, size, name)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "upload_piece", Usage: "upload_piece(session, offset, content)", API: true, CanFail: true,
			Doc: "PATCH /uploads/sessions/{id}: sends `content` (a string, at most 16 MiB) as the piece that starts at `offset`. `session` is the id or the dict upload_session returned. Returns the session; a refused piece (409 with code upload_offset) has the server's position in `received`.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sess starlark.Value
				var offset int64
				var content string
				if err := starlark.UnpackArgs("upload_piece", args, kwargs, "session", &sess, "offset", &offset, "content", &content); err != nil {
					return nil, err
				}
				id, err := sessionID(sess)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.SendUploadPiece(s.ctx, id, offset, []byte(content))
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "upload_session_get", Usage: "upload_session_get(session)", API: true, CanFail: true,
			Doc: "GET /uploads/sessions/{id}: how far the upload got (`received`), which is where a page that was reloaded goes on.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sess starlark.Value
				if err := starlark.UnpackArgs("upload_session_get", args, kwargs, "session", &sess); err != nil {
					return nil, err
				}
				id, err := sessionID(sess)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.GetUploadSession(s.ctx, id)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "upload_finish", Usage: "upload_finish(session)", API: true, CanFail: true,
			Doc: "POST /uploads/sessions/{id}/:finish: stores the file. Returns {id, size}, as upload() does.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sess starlark.Value
				if err := starlark.UnpackArgs("upload_finish", args, kwargs, "session", &sess); err != nil {
					return nil, err
				}
				id, err := sessionID(sess)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.FinishUploadSession(s.ctx, id)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "upload_session_delete", Usage: "upload_session_delete(session)", API: true, CanFail: true,
			Doc: "DELETE /uploads/sessions/{id}: gives the upload up.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sess starlark.Value
				if err := starlark.UnpackArgs("upload_session_delete", args, kwargs, "session", &sess); err != nil {
					return nil, err
				}
				id, err := sessionID(sess)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if err := ac.c.DeleteUploadSession(s.ctx, id); err != nil {
					return nil, apiErr(err)
				}
				return starlark.None, nil
			}},
		{Name: "windows_iso", Usage: "windows_iso(upload)", API: true, CanFail: true,
			Doc: "GET /uploads/{id}/windows: what the upload is if it is a Windows installation ISO (product, version, languages, editions, licences with their text and SHA-256, terms_url). A file that isn't one is a 422 with code iso_refused.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var up starlark.Value
				if err := starlark.UnpackArgs("windows_iso", args, kwargs, "upload", &up); err != nil {
					return nil, err
				}
				id, err := sessionID(up)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.InspectWindowsUpload(s.ctx, id)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "windows_box_create", Usage: "windows_box_create(upload, edition, name, wait=True, **request)", API: true, CanFail: true,
			Doc: "POST /boxes/:create: builds a Windows box from an uploaded ISO (fields: product_key, disk_gib, accept_licence, licence_sha256, keep_iso, fetch_drivers). Boxes the scenario creates are removed when it ends. The fake engine's builder installs nothing; a real Incus takes about 25 minutes (the scenario needs the capability windows-iso).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if len(args) != 3 {
					return nil, errors.New("windows_box_create takes the upload, the edition and the box name")
				}
				up, err := sessionID(args[0])
				if err != nil {
					return nil, err
				}
				edition, _ := starlark.AsString(args[1])
				name, _ := starlark.AsString(args[2])
				mine, body, err := requestKw(kwargs, "wait")
				if err != nil {
					return nil, err
				}
				body["upload"], body["edition"], body["name"] = up, edition, name
				var req api.WindowsBoxCreate
				if err := decodeInto(body, &req); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx)
				t0 := time.Now()
				op, err := ac.c.CreateWindowsBox(s.ctx, req)
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, boolOr(mine, "wait", true))
			}},
		{Name: "upload_to", Usage: "upload_to(env, machine, upload, destination, wait=True)", API: true, CanFail: true, Doc: "Copies an upload into a running machine; returns the operation.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, up, dest string
				wait := true
				if err := starlark.UnpackArgs("upload_to", args, kwargs, "env", &env, "machine", &machine, "upload", &up, "destination", &dest, "wait?", &wait); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				t0 := time.Now()
				op, err := ac.c.UploadToMachine(s.ctx, env, machine, api.UploadRequest{Upload: api.UploadID(up), Destination: api.GuestPath(dest)})
				if err != nil {
					return nil, apiErr(err)
				}
				return s.finishOp(ac, op, t0, wait)
			}},
	}
}

// sessionID takes an id, or the dict that upload_session, upload() or
// upload_finish returned.
func sessionID(v starlark.Value) (string, error) {
	if str, ok := starlark.AsString(v); ok {
		return str, nil
	}
	if d, ok := v.(*starlark.Dict); ok {
		if id, found, _ := d.Get(starlark.String("id")); found {
			if str, ok := starlark.AsString(id); ok {
				return str, nil
			}
		}
	}
	return "", errors.New("expected an id, or a dict with an id")
}

func namesToStrings(n []api.Name) []string {
	out := make([]string, len(n))
	for i, x := range n {
		out[i] = string(x)
	}
	return out
}

func jsonAny(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func tarOf(files *starlark.Dict) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	var names []string
	content := map[string]string{}
	for _, it := range files.Items() {
		k, ok1 := starlark.AsString(it[0])
		v, ok2 := starlark.AsString(it[1])
		if !ok1 || !ok2 {
			return nil, errors.New("files maps names to strings")
		}
		names = append(names, k)
		content[k] = v
	}
	sort.Strings(names)
	for _, n := range names {
		mode := int64(0o644)
		if strings.HasPrefix(content[n], "#!") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: mode, Size: int64(len(content[n])), ModTime: time.Unix(1700000000, 0)}); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(content[n])); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
