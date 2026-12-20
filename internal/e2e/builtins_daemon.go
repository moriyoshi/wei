package e2e

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"go.starlark.net/starlark"
)

func daemonBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "daemon_restart", Usage: "daemon_restart()", Needs: CapDaemonControl, CanFail: true,
			Doc: "Restarts the daemon cleanly (SIGTERM, as systemctl restart does) and returns once it answers again.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return starlark.None, s.target.DaemonRestart(s.ctx)
			}},
		{Name: "daemon_stop", Usage: "daemon_stop()", Needs: CapDaemonControl, CanFail: true,
			Doc: "Stops the daemon cleanly (systemctl stop) and returns how long that took, in seconds. Nothing answers until daemon_start(); a scenario that stops the daemon and ends without starting it is repaired by the harness, which starts it for the cleanup.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				t0 := time.Now()
				if err := s.target.DaemonStop(s.ctx); err != nil {
					return nil, err
				}
				return starlark.Float(time.Since(t0).Seconds()), nil
			}},
		{Name: "daemon_start", Usage: "daemon_start()", Needs: CapDaemonControl, CanFail: true,
			Doc: "Starts the daemon after daemon_stop() and returns once it answers.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return starlark.None, s.target.DaemonStart(s.ctx)
			}},
		{Name: "daemon_kill", Usage: "daemon_kill()", Needs: CapDaemonControl, CanFail: true,
			Doc: "Kills the daemon with SIGKILL, with no chance to clean up, and returns once it is back (its supervisor starts it again).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return starlark.None, s.target.DaemonKill(s.ctx)
			}},
		{Name: "daemon_pid", Usage: "daemon_pid()", Needs: CapDaemonControl, CanFail: true,
			Doc: "The daemon's process id, to prove that a restart happened.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				pid, err := s.target.DaemonPID(s.ctx)
				return starlark.MakeInt(pid), err
			}},
		{Name: "daemon_log", Usage: `daemon_log(since="scenario")`, CanFail: true,
			Doc: "The daemon's log. since=\"scenario\" (the default) is what it logged since this scenario began; \"all\" is everything the target has. On failure the report includes the scenario's part of it anyway.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				since := "scenario"
				if err := starlark.UnpackArgs("daemon_log", args, kwargs, "since?", &since); err != nil {
					return nil, err
				}
				t := s.start
				switch since {
				case "scenario":
				case "all":
					t = time.Time{}
				default:
					return nil, fmt.Errorf(`since is "scenario" or "all"`)
				}
				txt, err := s.target.DaemonLog(s.ctx, t)
				return starlark.String(txt), err
			}},
		{Name: "daemon_config", Usage: "daemon_config(yaml)", Needs: CapDaemonConfig, CanFail: true,
			Doc: "Replaces the daemon's config.yaml with the text and restarts the daemon. Returns when the daemon answers, which may be before Incus is ready (or ever, if the configuration under test makes setup fail): use wait_ready() to wait for Incus. The next env_reset (or the end of a scenario that used one) brings back the default configuration.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var yaml string
				if err := starlark.UnpackArgs("daemon_config", args, kwargs, "yaml", &yaml); err != nil {
					return nil, err
				}
				s.didReset = true
				return starlark.None, s.target.DaemonConfig(s.ctx, yaml)
			}},
		{Name: "env_reset", Usage: `env_reset(pool="dir", network=True, profile="full", https="", daemon_config="", privileged="auto", btrfs_mount=False, start_daemon=True)`, Needs: CapReset, CanFail: true,
			Doc: "Wipes Incus and the daemon's state and sets both up again as asked (the podman environment's envctl): pool dir, btrfs or none; the incusbr0 network; the default profile full or empty; an Incus HTTPS address (\"\" keeps envctl's default 127.0.0.1:8443, \"none\" turns it off); the daemon's config.yaml text; whether containers are privileged (auto: only if unprivileged ones cannot run). Everything in Incus is gone afterwards, so a scenario that calls it must not share the target with anything else: only targets with the `reset` capability allow it. After such a scenario the runner restores the default setup.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				o := DefaultReset
				profile := "full"
				start := true
				if err := starlark.UnpackArgs("env_reset", args, kwargs, "pool?", &o.Pool, "network?", &o.Network, "profile?", &profile, "https?", &o.HTTPS, "daemon_config?", &o.DaemonConfig, "privileged?", &o.Privileged, "btrfs_mount?", &o.BtrfsMount, "start_daemon?", &start); err != nil {
					return nil, err
				}
				o.EmptyProfile = profile == "empty"
				o.NoDaemon = !start
				switch o.Pool {
				case "dir", "btrfs", "none":
				default:
					return nil, errors.New(`pool is "dir", "btrfs" or "none"`)
				}
				if (o.Pool == "btrfs" || o.BtrfsMount) && s.caps.Missing(CapBtrfs) != "" {
					return nil, fmt.Errorf("btrfs is not available here (%s); declare requires(\"btrfs\")", s.caps.Missing(CapBtrfs))
				}
				return starlark.None, s.reset(o, start)
			}},
		{Name: "osapi_environment", Usage: `osapi_environment(https="", daemon_config="")`, Needs: CapOSAPI, CanFail: true,
			Doc: "Makes sure the IncusOS-compatible API is served, and Incus listens on the HTTPS address if one is given. Where the target may be reset, it does what env_reset(https=..., daemon_config=...) does. Where it may not (the host target), it changes nothing: the machine's own daemon must already serve the API (the capability osapi says so) and its Incus must already listen on the address, or the scenario is skipped.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				o := DefaultReset
				if err := starlark.UnpackArgs("osapi_environment", args, kwargs, "https?", &o.HTTPS, "daemon_config?", &o.DaemonConfig); err != nil {
					return nil, err
				}
				if s.caps.Missing(CapReset) == "" {
					return starlark.None, s.reset(o, true)
				}
				if o.HTTPS == "" {
					return starlark.None, nil
				}
				v, err := s.incusQuery("/1.0", "", starlark.None)
				if err != nil {
					return nil, err
				}
				got := ""
				if d, ok := v.(*starlark.Dict); ok {
					if c, ok, _ := d.Get(starlark.String("config")); ok {
						if cd, ok := c.(*starlark.Dict); ok {
							if a, ok, _ := cd.Get(starlark.String("core.https_address")); ok {
								got, _ = starlark.AsString(a)
							}
						}
					}
				}
				if got != o.HTTPS {
					return nil, &skipSignal{Reason: "this machine's Incus doesn't listen on " + o.HTTPS + " (core.https_address is " + strconv.Quote(got) + "), and it may not be reconfigured"}
				}
				return starlark.None, nil
			}},
	}
}

// reset wipes and sets up the target again, and takes what exists afterwards
// as the baseline of the leak check.
func (s *Session) reset(o ResetOptions, start bool) error {
	s.didReset = true
	if err := s.target.Reset(s.ctx, o); err != nil {
		return err
	}
	s.world = World{}
	if c, err := s.api(""); err == nil && start {
		if w, err := gatherWorld(s.ctx, s.target, c.c); err == nil {
			s.world = w
		}
	}
	return nil
}
