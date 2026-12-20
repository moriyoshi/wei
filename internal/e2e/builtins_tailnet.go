package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/tailnetsim"
)

// The simulated tailnet (internal/tailnetsim): Tailscale's own test control
// server, DERP and STUN, and peers, in a network namespace with no way out,
// with the host program (wei-tailscale) beside them. The daemon
// serves the program through its narrow socket; which machines may join is
// chosen through the daemon's API, as a person does (tailnet_enable).

// TailnetProgramEnv names the host program (default /opt/incus-test/wei-tailscale).
const TailnetProgramEnv = "WEI_E2E_TAILNET_PROGRAM"

const (
	tailnetProgramDefault = "/opt/incus-test/wei-tailscale"
	tailnetConfigFile     = "/etc/wei/config.yaml"
	tailnetNarrowSocket   = "/run/wei/narrow.sock"
	// tailnetListFile is where the daemon keeps the machines that a person chose.
	tailnetListFile = "/var/lib/wei/tailnet.json"
	// tailnetChoiceFile is where the daemon keeps whether a person turned the feature on.
	tailnetChoiceFile = "/var/lib/wei/tailnet-feature.json"
)

type tailnetState struct {
	dir  string
	real bool // against the person's own tailnet (tailnet_start_real)
}

// TailnetKeyFileEnv names the file that holds an auth key. It is the only way to
// reach a real tailnet: the runner never asks for a key, never reads one from
// anywhere else, and passes on the path only (never the key: not in a process
// argument, a log or the evidence).
const TailnetKeyFileEnv = "WEI_E2E_TAILNET_KEYFILE"

func tailnetRealCap() Cap {
	path := os.Getenv(TailnetKeyFileEnv)
	if path == "" {
		return Cap{Reason: "no real tailnet is named: set " + TailnetKeyFileEnv + " to the path of a file with an auth key (mode 0600) to run the scenarios that use it"}
	}
	st, err := os.Stat(path)
	if err != nil {
		return Cap{Reason: TailnetKeyFileEnv + ": " + err.Error()}
	}
	if st.Mode().Perm()&0o077 != 0 {
		return Cap{Reason: fmt.Sprintf("%s: %s is readable by others (mode %o); make it 0600", TailnetKeyFileEnv, path, st.Mode().Perm())}
	}
	if os.Geteuid() != 0 {
		return Cap{Reason: "needs root (the daemon's narrow socket and its service)"}
	}
	if _, err := os.Stat(tailnetProgram()); err != nil {
		return Cap{Reason: "the host program is not there: " + err.Error()}
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return Cap{Reason: "no /dev/net/tun on this machine"}
	}
	return Cap{OK: true}
}

func tailnetProgram() string {
	if v := os.Getenv(TailnetProgramEnv); v != "" {
		return v
	}
	return tailnetProgramDefault
}

// tailnetCaps says whether the simulated tailnet can run here.
func tailnetCap() Cap {
	if os.Geteuid() != 0 {
		return Cap{Reason: "the simulated tailnet needs root (a network namespace of its own)"}
	}
	if _, err := os.Stat(tailnetProgram()); err != nil {
		return Cap{Reason: "the host program is not there: " + err.Error() + " (build it with `make e2e-runner`; " + TailnetProgramEnv + " names another)"}
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		return Cap{Reason: "no /dev/net/tun on this machine"}
	}
	return Cap{OK: true}
}

func (s *Session) writeHostFile(path, content string, mode string) error {
	_, err := s.hostCmd("mkdir -p \"$(dirname "+shQuote(path)+")\" && cat >"+shQuote(path)+" <<'TAILNET_EOF'\n"+content+"\nTAILNET_EOF\nchmod "+mode+" "+shQuote(path), true, 20*time.Second)
	return err
}

// tailnetEvidence is the tail of what the host program and the simulation said.
func (s *Session) tailnetEvidence() string {
	if s.tailnet == nil {
		return ""
	}
	res, err := s.target.RunHost(s.ctx, "tail -n 25 "+shQuote(s.tailnet.dir+"/program.log")+" 2>&1 | cut -c1-300; echo '--- simulation:'; tail -n 15 "+shQuote(s.tailnet.dir+"/sim.log")+" 2>&1 | cut -c1-300")
	if err != nil {
		return ""
	}
	return "\n--- host program log (tail):\n" + strings.TrimSpace(res.Output)
}

func (s *Session) tailnetCall(req tailnetsim.Request) (tailnetsim.Response, error) {
	if s.tailnet == nil {
		return tailnetsim.Response{}, errors.New("no simulated tailnet: call tailnet_start() first")
	}
	secs := req.Timeout
	if secs <= 0 {
		secs = 20
	}
	var d net.Dialer
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(secs*float64(time.Second))+5*time.Second)
	defer cancel()
	c, err := d.DialContext(ctx, "unix", s.tailnet.dir+"/sim.sock")
	if err != nil {
		return tailnetsim.Response{}, fmt.Errorf("the simulated tailnet does not answer: %w%s", err, s.tailnetEvidence())
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return tailnetsim.Response{}, err
	}
	var resp tailnetsim.Response
	if err := json.NewDecoder(c).Decode(&resp); err != nil {
		return tailnetsim.Response{}, fmt.Errorf("the simulated tailnet's answer: %w", err)
	}
	if resp.Error != "" {
		return resp, &failure{Msg: req.Op + ": " + resp.Error + s.tailnetEvidence()}
	}
	return resp, nil
}

func respDict(r tailnetsim.Response) *starlark.Dict {
	list := func(in []string) []any {
		out := make([]any, len(in))
		for i, s := range in {
			out[i] = s
		}
		return out
	}
	return dictOf("text", r.Text, "lines", list(r.Lines), "ip4", r.IP4, "ip6", r.IP6, "number", r.Number, "names", list(r.Names))
}

func (s *Session) tailnetStart(real, noHostKey, featureOn bool) (starlark.Value, error) {
	if s.tailnet != nil {
		return nil, errors.New("tailnet_start(): the simulated tailnet is running already")
	}
	prog := tailnetProgram()
	dir := "/tmp/e2e-tailnet-" + s.cfg.RunID + "-" + fmt.Sprint(time.Now().UnixNano()%100000)
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	s.tailnet = &tailnetState{dir: dir, real: real}
	if _, err := s.hostCmd("mkdir -p "+shQuote(dir)+" && chmod 700 "+shQuote(dir), true, 20*time.Second); err != nil {
		return nil, err
	}
	// Cleanup first, so that a failure in the middle leaves nothing behind.
	s.addCleanup(cleanup{what: "the simulated tailnet", do: func(ctx context.Context) error {
		// The daemon's configuration is put back as it was before this run changed it.
		_, _ = s.target.RunHost(ctx, "if [ -f "+shQuote(dir+"/sim.pid")+" ]; then kill $(cat "+shQuote(dir+"/sim.pid")+") 2>/dev/null; sleep 1; kill -9 $(cat "+shQuote(dir+"/sim.pid")+") 2>/dev/null; fi; "+
			"if [ -f "+shQuote(dir+"/config.saved")+" ]; then cp -p "+shQuote(dir+"/config.saved")+" "+shQuote(tailnetConfigFile)+"; else rm -f "+shQuote(tailnetConfigFile)+"; fi; "+
			// The list of chosen machines is the run's: a later scenario starts with none (machines that were destroyed stay in
			// the list as `missing` until a person removes them, which is what the product does).
			"rm -f "+shQuote(tailnetListFile)+" "+shQuote(tailnetChoiceFile))
		if err := s.target.DaemonRestart(ctx); err != nil {
			return err
		}
		return nil
	}})
	// The feature is turned on the way a person does it: in the daemon's configuration. The auth key
	// file is only looked at by the daemon (the simulated control server takes any key; with
	// tailnet_start_real the program is given the person's own file).
	keyFile := dir + "/authkey"
	if real {
		keyFile = os.Getenv(TailnetKeyFileEnv)
	} else if !noHostKey {
		if err := s.writeHostFile(keyFile, "tskey-simulated", "600"); err != nil {
			return nil, err
		}
	}
	if _, err := s.hostCmd("if [ -f "+shQuote(tailnetConfigFile)+" ]; then cp -p "+shQuote(tailnetConfigFile)+" "+shQuote(dir+"/config.saved")+"; fi", true, 20*time.Second); err != nil {
		return nil, err
	}
	// The scenario runs the program itself (in the simulation's network namespace), so the daemon is told not to start the
	// service. With featureOn false the file does not settle the feature: tailnet_switch() turns it on, as a person does.
	enabled := "  enabled: true\n"
	if !featureOn {
		enabled = ""
	}
	if err := s.writeHostFile(tailnetConfigFile, "tailscale:\n"+enabled+"  manage_service: false\n  authkey_file: "+keyFile, "644"); err != nil {
		return nil, err
	}
	// A list and a choice left by an earlier run (a crash before its cleanup) are not this run's.
	if _, err := s.hostCmd("rm -f "+shQuote(tailnetListFile)+" "+shQuote(tailnetChoiceFile), true, 20*time.Second); err != nil {
		return nil, err
	}
	if err := s.target.DaemonRestart(s.ctx); err != nil {
		return nil, err
	}
	netns, extra := "unshare -n ", ""
	if real {
		// The person's own tailnet: the computer's own network, devices named by this run, the key by its path only.
		netns = ""
		extra = " --key-file " + shQuote(os.Getenv(TailnetKeyFileEnv)) + " --prefix " + shQuote("e2e-"+s.cfg.RunID+"-")
	}
	if noHostKey {
		extra += " --no-host-key"
	}
	start := "cd " + shQuote(dir) + " && (setsid nohup " + netns + shQuote(self) + " tailnet-sim --dir " + shQuote(dir) + " --program " + shQuote(prog) + " --narrow-socket " + shQuote(tailnetNarrowSocket) + extra + " >" + shQuote(dir+"/sim.out") + " 2>&1 </dev/null & echo $! >" + shQuote(dir+"/sim.pid") + ")"
	if _, err := s.hostCmd(start, true, 30*time.Second); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(40 * time.Second)
	for {
		res, _ := s.target.RunHost(s.ctx, "test -e "+shQuote(dir+"/ready")+" && (cat "+shQuote(dir+"/control.url")+" 2>/dev/null; true)")
		if res.Code == 0 {
			return dictOf("control_url", strings.TrimSpace(res.Output), "dir", dir), nil
		}
		if time.Now().After(deadline) {
			out, _ := s.target.RunHost(s.ctx, "tail -n 20 "+shQuote(dir+"/sim.out")+" "+shQuote(dir+"/sim.log")+" 2>&1")
			return nil, fmt.Errorf("the simulated tailnet did not come up in 40 s:\n%s", strings.TrimSpace(out.Output))
		}
		if err := sleepCtx(s.ctx, 300*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// nodeName is how the program names a machine's device (internal/narrow.Node).
func tailnetNode(env, machine string) string { return machine + "-" + env }

func tailnetBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "tailnet_start", Usage: "tailnet_start(host_key=True, feature_on=True)", Needs: CapTailnet, CanFail: true,
			Doc: "Starts a simulated tailnet in the machine the daemon runs on: Tailscale's own test control server, DERP and STUN, in a network namespace with no way out (a meter counts what tries to leave it), the host program wei-tailscale given that control server's address, and the daemon restarted with its narrow socket. No machine is a member yet (tailnet_enable). Everything is removed when the scenario ends. Returns {control_url, dir}; the program's and the simulation's logs are in dir (program.log, sim.log) and are part of the evidence of every tailnet_* failure. host_key=False starts the program without a host-wide auth key (only environments with a key of their own can join, and the others say that no key is there). feature_on=False leaves the feature off, as it is on a new computer: the program waits for the narrow socket until tailnet_switch(True).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				hostKey, featureOn := true, true
				if err := starlark.UnpackArgs("tailnet_start", args, kwargs, "host_key?", &hostKey, "feature_on?", &featureOn); err != nil {
					return nil, err
				}
				return s.tailnetStart(false, !hostKey, featureOn)
			}},
		{Name: "tailnet_switch", Usage: "tailnet_switch(on)", Needs: CapDaemonControl, CanFail: true,
			Doc: "Turns the Tailscale feature on or off in the running daemon the way a person does (PUT /tailnet on its socket: `wei tailnet on|off`, the switch of the web UI). On: the daemon opens the narrow socket and, unless the configuration says manage_service: false, starts the program's systemd service; off: it stops the service and closes the socket. Returns the overview ({configured, locked, program, problems, ...}). A refusal (the configuration file settles it) fails with its message.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var on bool
				if err := starlark.UnpackArgs("tailnet_switch", args, kwargs, "on", &on); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				o, err := ac.c.SetTailnet(s.ctx, on)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(o)
			}},
		{Name: "tailnet_start_real", Usage: "tailnet_start_real()", Needs: CapTailnetReal, CanFail: true,
			Doc: "Like tailnet_start(), but against the person's REAL tailnet, with the auth key in the file that WEI_E2E_TAILNET_KEYFILE names (the path is the only thing passed on; the key never appears in a process argument, a log or the evidence). The devices of the run (the program's and the peers') are ephemeral and named `e2e-<run>-...`, so they can be told from the person's own, and they go when the run ends. What needs the simulated control server (tailnet_call ops jail, control, leaks, nodes, bait) is refused. Only runs when the person named the file.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("tailnet_start_real", args, kwargs); err != nil {
					return nil, err
				}
				return s.tailnetStart(true, false, true)
			}},
		{Name: "tailnet_set_host_key", Usage: "tailnet_set_host_key(key)", Needs: CapDaemonControl, CanFail: true,
			Doc: "Keeps the host-wide auth key the way a person does (PUT /tailnet/auth-key on the daemon's socket). The key is not echoed in an error or in the evidence.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var key string
				if err := starlark.UnpackArgs("tailnet_set_host_key", args, kwargs, "key", &key); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if _, err := ac.c.SetTailnetAuthKey(s.ctx, key); err != nil {
					return nil, apiErr(err)
				}
				return starlark.None, nil
			}},
		{Name: "tailnet_clear_host_key", Usage: "tailnet_clear_host_key()", Needs: CapDaemonControl, CanFail: true,
			Doc: "Removes the host-wide auth key (DELETE /tailnet/auth-key).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("tailnet_clear_host_key", args, kwargs); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if _, err := ac.c.ClearTailnetAuthKey(s.ctx); err != nil {
					return nil, apiErr(err)
				}
				return starlark.None, nil
			}},
		{Name: "tailnet_enable", Usage: "tailnet_enable(env, machine, incoming_only=False, dns=True, ssh=False, wait=True, timeout=60, follow_recreate=False)", Needs: CapTailnet, CanFail: true,
			Doc: "Makes the machine a member of the simulated tailnet the way a person does: PUT /environments/{env}/machines/{machine}/tailnet on the daemon's socket. With wait, returns when the machine's device is online and its link is attached. incoming_only: connections that the machine starts are refused; dns: the machine may ask the network's MagicDNS; ssh: Tailscale SSH answers on port 22. The membership is bound to the machine as it is now (its Incus volatile.uuid); follow_recreate=True binds it to the name instead. An error of the API fails with its message (a machine that is not made yet, a daemon that has the feature off). Returns {node, ip4, ip6}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				incoming, dns, ssh, wait, follow := false, true, false, true, false
				timeout := number(60)
				if err := starlark.UnpackArgs("tailnet_enable", args, kwargs, "env", &env, "machine", &machine, "incoming_only?", &incoming, "dns?", &dns, "ssh?", &ssh, "wait?", &wait, "timeout?", &timeout, "follow_recreate?", &follow); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_enable(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if _, err := ac.c.EnableTailnet(s.ctx, env, machine, api.TailnetRequest{IncomingOnly: incoming, DNS: &dns, SSH: ssh, FollowRecreate: follow}); err != nil {
					return nil, apiErr(err)
				}
				node := tailnetNode(env, machine)
				if !wait {
					return dictOf("node", node), nil
				}
				return s.tailnetWaitMember(node, time.Duration(float64(timeout)*float64(time.Second)))
			}},
		{Name: "tailnet_disable", Usage: "tailnet_disable(env, machine, wait=True, timeout=60)", Needs: CapTailnet, CanFail: true,
			Doc: "Takes the machine off the tailnet the way a person does (DELETE .../tailnet): the host program removes its device from the tailnet and the machine's interface goes. With wait, returns when the device has logged out (the control server keeps its record, with an expired key).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				wait := true
				timeout := number(60)
				if err := starlark.UnpackArgs("tailnet_disable", args, kwargs, "env", &env, "machine", &machine, "wait?", &wait, "timeout?", &timeout); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_disable(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if err := ac.c.DisableTailnet(s.ctx, env, machine); err != nil {
					return nil, apiErr(err)
				}
				if !wait {
					return starlark.None, nil
				}
				node := tailnetNode(env, machine)
				deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
				for {
					// The control server keeps the record of a device that logged out; the host program says that it did.
					r, err := s.tailnetCall(tailnetsim.Request{Op: "node_online", Target: node})
					if err != nil {
						return nil, err
					}
					if r.Text != "online" {
						return starlark.None, nil
					}
					if time.Now().After(deadline) {
						return nil, &failure{Msg: "tailnet_disable(): " + node + " is still online at the control server after " + fmt.Sprint(float64(timeout)) + " s" + s.tailnetEvidence()}
					}
					if err := sleepCtx(s.ctx, 500*time.Millisecond); err != nil {
						return nil, err
					}
				}
			}},
		{Name: "tailnet_enable_all", Usage: "tailnet_enable_all(env, incoming_only=False, dns=True, ssh=False, follow_recreate=False, future=False)", Needs: CapTailnet, CanFail: true,
			Doc: "Puts every machine of the environment on the simulated tailnet with one set of settings, the way a person does: PUT /environments/{env}/tailnet/members. Does not wait for the devices. Returns {results: [{machine, ok, error?, member?}], default?}; a machine that can't be done (not made yet) is a result with ok false and error.code, the others are done. future=True also makes the settings the environment's default: a machine made or made again later joins by itself (within a few seconds of being made); without it a default is ended.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				incoming, dns, ssh, follow, future := false, true, false, false, false
				if err := starlark.UnpackArgs("tailnet_enable_all", args, kwargs, "env", &env, "incoming_only?", &incoming, "dns?", &dns, "ssh?", &ssh, "follow_recreate?", &follow, "future?", &future); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_enable_all(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.EnableTailnetAll(s.ctx, env, api.TailnetMembersRequest{Settings: api.TailnetRequest{IncomingOnly: incoming, DNS: &dns, SSH: ssh, FollowRecreate: follow}, IncludeFuture: future})
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "tailnet_disable_all", Usage: "tailnet_disable_all(env)", Needs: CapTailnet, CanFail: true,
			Doc: "Takes every member of the environment off the tailnet and ends its default (DELETE /environments/{env}/tailnet/members). Does not wait for the devices to log out. Returns {results: [{machine, ok}]}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				if err := starlark.UnpackArgs("tailnet_disable_all", args, kwargs, "env", &env); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_disable_all(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				r, err := ac.c.DisableTailnetAll(s.ctx, env)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(r)
			}},
		{Name: "tailnet_default_off", Usage: "tailnet_default_off(env)", Needs: CapTailnet, CanFail: true,
			Doc: "Ends the environment's default and leaves its machines as they are (DELETE /environments/{env}/tailnet/default).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				if err := starlark.UnpackArgs("tailnet_default_off", args, kwargs, "env", &env); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_default_off(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				if err := ac.c.ClearTailnetDefault(s.ctx, env); err != nil {
					return nil, apiErr(err)
				}
				return starlark.None, nil
			}},
		{Name: "tailnet_status", Usage: "tailnet_status(env, machine)", Needs: CapTailnet, CanFail: true,
			Doc: "What the daemon says about the machine's membership (GET .../tailnet): {environment, machine, enabled, state, node, ip4, ip6, incoming_only, dns, ssh, follow_recreate, dns_status, message}. state is off, pending, up, link_down, halted, replaced, missing, program_away or error. tailnet_overview() is the whole picture.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("tailnet_status", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				m, err := ac.c.MachineTailnet(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(m)
			}},
		{Name: "tailnet_overview", Usage: "tailnet_overview()", Needs: CapTailnet, CanFail: true,
			Doc: "GET /tailnet: {configured, program: {connected}, tailnet, problems, machines: [...], environment_keys: [...], environment_defaults: [{environment, settings}]}; a machine has key (environment or host) and tailnet, an environment key has environment, auth_key_set, ephemeral, held. Never a key.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("tailnet_overview", args, kwargs); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				o, err := ac.c.Tailnet(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(o)
			}},
		{Name: "tailnet_call", Usage: "tailnet_call(op, peer='', target='', port=0, proto='', data='', bytes=0, dir='', count=0, down=False, a='', b='', timeout=20)", Needs: CapTailnet, CanFail: true,
			Doc: "One command to the simulated tailnet; lib/tailnet.star wraps the useful ones. Returns {text, lines, ip4, ip6, number, names}. An error of the command fails with its message and the tail of the host program's and the simulation's logs. Ops: peer_add (peer) starts a node 'peer' with the services on 7000 (TCP probe, UDP probe) and 7001 (answers with the caller's address); peer_stop; peer_ping (peer, target=address); peer_tcp (peer, target, port, data: sends data, half-closes, returns what comes back); peer_udp (same, one datagram); peer_rate (peer, target, port, bytes, dir=up|down: MB/s against a probe server); peer_rtt (peer, target, port, count: median round trip in ms); peer_serve (peer, port, proto: an echo service on the peer that records who came); peer_seen (peer: the remote addresses it has seen, in names); peer_resolve (peer, target=name: where the peer's MagicDNS sends the name, in text); peer_status; nodes (the names the control server knows); node_online (target=name: text online (the host program says the device is up; a halted machine keeps its device), loggedout or unknown); node_addrs (target=name: ip4, ip6); jail (a, b: the two nodes can no longer talk, as a rule of the tailnet; with down=True the rule is lifted); control (down=True: the control server is away; down=False: it is back at the same address); program (target=start|stop|kill: the host program); program_log (count=N: the last lines of the host program's log); state_dirs (the host program's directories of device keys, one line each, name, or name followed by pending when kept only to log the device out later; number = how many); leaks (what tried to leave the namespace: lines and number); stats (asks the program to log its counters).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var r tailnetsim.Request
				timeout := number(20)
				if err := starlark.UnpackArgs("tailnet_call", args, kwargs, "op", &r.Op, "peer?", &r.Peer, "target?", &r.Target, "port?", &r.Port, "proto?", &r.Proto, "data?", &r.Data, "bytes?", &r.Bytes, "dir?", &r.Dir, "count?", &r.Count, "down?", &r.Down, "a?", &r.A, "b?", &r.B, "timeout?", &timeout); err != nil {
					return nil, err
				}
				r.Timeout = float64(timeout)
				resp, err := s.tailnetCall(r)
				if err != nil {
					return nil, err
				}
				return respDict(resp), nil
			}},
		{Name: "tailnet_env_key", Usage: "tailnet_env_key(env, key, ephemeral=False)", Needs: CapTailnet, CanFail: true,
			Doc: "Gives the environment an auth key of its own the way a person does: PUT /environments/{env}/tailnet/auth-key on the daemon's socket (the daemon hands it to the host program over the narrow socket, which keeps it). Its machines join with it, and with the host-wide key when it has none. Returns {auth_key_set, ephemeral, held}. The key is not echoed in an error or in the evidence. `tailnet_call('require_key', data=KEY)` makes the simulated control server accept that key only (the host-wide key of the simulation is none); `env_key_files` lists what the program keeps and their modes; `key_seen` (data=KEY) counts the files of the logs and the devices' folders that hold the key (it should be none).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, key string
				ephemeral := false
				if err := starlark.UnpackArgs("tailnet_env_key", args, kwargs, "env", &env, "key", &key, "ephemeral?", &ephemeral); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_env_key(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.SetEnvironmentTailnetKey(s.ctx, env, key, ephemeral)
				if err != nil {
					return nil, apiErr(err)
				}
				return dictOf("auth_key_set", v.AuthKeySet, "ephemeral", v.Ephemeral, "held", v.Held), nil
			}},
		{Name: "tailnet_env_key_remove", Usage: "tailnet_env_key_remove(env)", Needs: CapTailnet, CanFail: true,
			Doc: "Takes the environment's own auth key away (DELETE /environments/{env}/tailnet/auth-key). Returns {auth_key_set}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env string
				if err := starlark.UnpackArgs("tailnet_env_key_remove", args, kwargs, "env", &env); err != nil {
					return nil, err
				}
				if s.tailnet == nil {
					return nil, errors.New("tailnet_env_key_remove(): call tailnet_start() first")
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.ClearEnvironmentTailnetKey(s.ctx, env)
				if err != nil {
					return nil, apiErr(err)
				}
				return dictOf("auth_key_set", v.AuthKeySet), nil
			}},
		{Name: "tailnet_logs", Usage: "tailnet_logs()", Needs: CapTailnet, CanFail: true,
			Doc: "The tail of the host program's log and the simulation's log, as one text.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				return starlark.String(s.tailnetEvidence()), nil
			}},
	}
}

// tailnetWaitMember waits until the control server has the node online and the program says the link of that device is attached.
func (s *Session) tailnetWaitMember(node string, timeout time.Duration) (starlark.Value, error) {
	deadline := time.Now().Add(timeout)
	for {
		r, err := s.tailnetCall(tailnetsim.Request{Op: "node_online", Target: node})
		if err != nil {
			return nil, err
		}
		if r.Text == "online" {
			// The link of THIS device is attached: the last "link attached" of the node comes after the last
			// "device is up" (a machine enabled again has a new device with the old one's name, and the old
			// one's lines are still in the log) and no "link ended" came after it.
			res, _ := s.target.RunHost(s.ctx, "awk -v n="+shQuote(node)+` 'index($0, "node=") && $0 ~ ("node=" n "( |$)") { if ($0 ~ /msg="device is up"/) up = NR; if ($0 ~ /msg="link attached"/) att = NR; if ($0 ~ /msg="link ended"/) ended = NR } END { exit !(att > up && att > ended) }' `+shQuote(s.tailnet.dir+"/program.log"))
			if res.Code == 0 {
				a, err := s.tailnetCall(tailnetsim.Request{Op: "node_addrs", Target: node})
				if err != nil {
					return nil, err
				}
				return dictOf("node", node, "ip4", a.IP4, "ip6", a.IP6), nil
			}
		}
		if time.Now().After(deadline) {
			return nil, &failure{Msg: fmt.Sprintf("tailnet_enable(): %s is not a member after %.0f s (control says %q)%s", node, timeout.Seconds(), r.Text, s.tailnetEvidence())}
		}
		if err := sleepCtx(s.ctx, 500*time.Millisecond); err != nil {
			return nil, err
		}
	}
}
