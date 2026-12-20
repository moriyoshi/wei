package manifest

import (
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// A plugin comes with the list of the permissions it requires (.agents/docs/design/plugins.md, "As built: phase 1b"). A permission is a
// string `kind:name`:
//
//	volume:<name>              keeps data in a volume of the environment (the manifest's volume of that name)
//	callback:<name>            may ask the daemon for <name> (machines.list)
//	serves-machines:<endpoint> machines of the environment may call the endpoint (the agent makes a socket or a port for it in each machine)
//	serves-agents:<endpoint>   AI agents (mcp) may call the endpoint
//	egress:<host>:<port>       may ask to reach <host> on <port> (through the daemon: a person allows each; first-party plugins only)
//	egress:daemon              the daemon may make rules for the plugin's own features (a Gossip remote's host)
//	feature:<need>             a feature of the daemon calls the plugin (egress-inspection: while it is down, inspected connections are refused)
//	otlp-sink:<signals>        the daemon delivers the OpenTelemetry of the machines the plugin serves to it (logs+traces+metrics, the ones it takes)
//
// The manifest writes the list out (Manifest.Permissions) and Validate checks that it is exactly what the rest of the manifest uses. A person
// accepts the list when turning the plugin on; the daemon stores the accepted list with the record, and refuses at run time anything that is
// not in it. The hash of the manifest covers the list, so a plugin that asks for more is another manifest, which a person accepts again.

// Permission ids are built here and only here (the PermX functions).
func PermVolume(name string) string   { return api.PermissionVolume + ":" + name }
func PermCallback(name string) string { return api.PermissionCallback + ":" + name }
func PermMachines(ep string) string   { return api.PermissionMachines + ":" + ep }
func PermAgents(ep string) string     { return api.PermissionAgents + ":" + ep }
func PermFeature(name string) string  { return api.PermissionFeature + ":" + name }

// RequiredPermissions derives what a manifest's fields use, sorted: the list that Permissions must be.
func (m Manifest) RequiredPermissions() []string {
	var out []string
	for _, v := range m.Volumes {
		out = append(out, PermVolume(v.Name))
	}
	for _, t := range m.VolumeTemplates {
		out = append(out, PermVolume(t.Name))
	}
	for _, c := range m.Callbacks {
		out = append(out, PermCallback(c))
	}
	for _, e := range m.Endpoints {
		if slices.Contains(e.Callers, api.PluginCallerMachine) {
			out = append(out, PermMachines(e.Name))
		}
		if slices.Contains(e.Callers, api.PluginCallerMCP) {
			out = append(out, PermAgents(e.Name))
		}
	}
	for _, e := range m.Egress {
		out = append(out, api.PermissionEgress+":"+e)
	}
	for _, n := range m.Needs {
		out = append(out, PermFeature(n))
	}
	if m.OTLPSink != nil {
		out = append(out, PermOTLPSink(*m.OTLPSink))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// permissionKind returns the kind of a permission id ("" when it has none).
func permissionKind(id string) string {
	k, _, ok := strings.Cut(id, ":")
	if !ok {
		return ""
	}
	return k
}

func (m Manifest) checkPermissions() error {
	if len(m.Permissions) > api.MaxPluginPermissions {
		return fmt.Errorf("permissions: more than %d", api.MaxPluginPermissions)
	}
	want := m.RequiredPermissions()
	have := map[string]bool{}
	for i, p := range m.Permissions {
		switch permissionKind(p) {
		case api.PermissionVolume, api.PermissionCallback, api.PermissionMachines, api.PermissionAgents, api.PermissionEgress, api.PermissionFeature, api.PermissionOTLPSink:
		default:
			return fmt.Errorf("permissions/%d: %q must be volume:NAME, callback:NAME, serves-machines:NAME, serves-agents:NAME, egress:NAME, feature:NAME or otlp-sink:SIGNALS", i, p)
		}
		if len(p) > 80 || strings.ContainsAny(p, " \r\n\x00") {
			return fmt.Errorf("permissions/%d: %q is not an id (no space, at most 80 characters)", i, p)
		}
		if have[p] {
			return fmt.Errorf("permissions/%d: %q is listed twice", i, p)
		}
		have[p] = true
		if !slices.Contains(want, p) {
			return fmt.Errorf("permissions/%d: %q asks for something that nothing in the manifest uses", i, p)
		}
	}
	for _, p := range want {
		if !have[p] {
			return fmt.Errorf("permissions: the manifest uses %q and does not list it", p)
		}
	}
	return nil
}

// PermissionViews says each permission of the manifest in words, for the person who accepts them.
func (m Manifest) PermissionViews() []api.PluginPermission {
	out := []api.PluginPermission{}
	for _, id := range m.Permissions {
		kind, name, _ := strings.Cut(id, ":")
		out = append(out, api.PluginPermission{ID: id, Kind: kind, Summary: m.permissionWords(kind, name), Class: m.permissionClass(id)})
	}
	slices.SortFunc(out, func(a, b api.PluginPermission) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// permissionClass is elevated for what a third-party plugin is told about the environment: the names and states of its machines. A built-in
// plugin's permissions are all standard (a person turned the package on, and the package is the daemon's).
func (m Manifest) permissionClass(id string) string {
	if m.Image.Kind == api.PluginImagePackage && id == PermCallback(CallbackMachinesList) {
		return api.PermissionElevated
	}
	// What the machines' applications and the journal write can hold secrets: a third-party sink is told them, so a person types its name to accept.
	if m.Image.Kind == api.PluginImagePackage && permissionKind(id) == api.PermissionOTLPSink {
		return api.PermissionElevated
	}
	return api.PermissionStandard
}

func (m Manifest) EndpointNamed(name string) (Endpoint, bool) {
	for _, e := range m.Endpoints {
		if e.Name == name {
			return e, true
		}
	}
	return Endpoint{}, false
}

func (m Manifest) permissionWords(kind, name string) string {
	switch kind {
	case api.PermissionVolume:
		for _, v := range m.Volumes {
			if v.Name == name {
				return fmt.Sprintf("Keeps its data in the volume %s of the environment (up to %s). No machine has that volume, and it stays when machines are destroyed.", m.VolumeName(v), humanBytes(v.QuotaBytes))
			}
		}
		for _, t := range m.VolumeTemplates {
			if t.Name != name {
				continue
			}
			who := "every machine that asks for the shared mount"
			vol := m.VolumeFor(t, "")
			if t.Per == api.PluginTemplateMachine {
				who = "one volume for each machine that asks for the shared mount, which only that machine has"
				vol = m.VolumeFor(t, "<machine>")
			}
			return fmt.Sprintf("Has the volume %s of the environment (up to %s) for %s: the plugin has it %s at %s, the machine %s at %s. The daemon says which machines are members, by their specs; the plugin can't add one or take one away.",
				vol, humanBytes(t.QuotaBytes), who, accessWord(t.PluginAccess), t.PluginPath, accessWord(t.MachineAccess), t.MachinePath)
		}
	case api.PermissionCallback:
		switch name {
		case CallbackMachinesList:
			return "Asks the daemon which machines the environment has and whether each is running."
		case CallbackGossipMachineConfig:
			return "Asks the daemon what a machine's spec says of gathering for the environment's Gossip repository: which working trees and notes sources the machine's agent snapshots, when, and which folders it shares with the host (those are never gathered). The plugin passes it on to that machine's agent."
		case CallbackSignSSHSIG:
			return "Asks the daemon to sign a commit that it is publishing for a push that a person or a rule of a remote let go, with a key of the daemon's own SSH agent (never one the plugin holds). The daemon signs only while such a push is under way, only commits made from the trees it was shown, and only in the signature namespace git."
		case CallbackEgressTrustCoverage:
			return "Asks the daemon which programs each machine's agent reported as trusting the environment's root, for the plugin's own environment (read only). The plugin passes it on to an AI agent that a person granted the tool certs_trust_coverage."
		case CallbackCertsIssueService:
			return "Asks the daemon, which asks the environment's certificate manager, for a certificate for its own name in the environment's zone, for a key it makes and keeps itself. The daemon fixes the name; the plugin can't ask for another."
		}
		return "Asks the daemon for " + name + "."
	case api.PermissionMachines:
		if e, ok := m.EndpointNamed(name); ok {
			where := "a Unix socket of the machine's user"
			if e.Listener.Kind == ListenLoopback {
				where = fmt.Sprintf("port %d of the machine's loopback, which any user of the machine can reach", e.Listener.Port)
			}
			what := "a stream of bytes"
			if e.Kind == api.PluginEndpointHTTP {
				what = strings.Join(e.Methods, "/") + " " + e.Path
			}
			return fmt.Sprintf("Machines of the environment can call its endpoint %s (%s): each machine's guest agent opens %s for it.", name, what, where)
		}
	case api.PermissionAgents:
		return "AI agents connected to the daemon can call its endpoint " + name + "."
	case api.PermissionEgress:
		if name == api.PluginEgressDaemon {
			return "The daemon may let it reach hosts that a person set up for one of its features (the remotes of the environment's Gossip repository), with the credentials the daemon holds: it never sees them. A person names each such host in the plugin's own settings."
		}
		return "May ask to reach " + name + " on the network. It has no network card: it asks through the daemon, which refuses everything else and asks a person about this."
	case api.PermissionOTLPSink:
		return sinkWords(m.OTLPSink)
	case api.PermissionFeature:
		switch name {
		case "egress-inspection":
			return "HTTPS inspection uses it: the egress proxy asks it for the certificates it shows machines. While it is not running, an inspected connection is refused unless the daemon already holds a certificate for the name that is still valid (an environment can opt out), and is never let through without inspection."
		}
		return "The daemon's feature " + name + " calls it."
	}
	return "Uses " + kind + " " + name + "."
}

func accessWord(a string) string {
	if a == string(api.VolumeRO) {
		return "read-only"
	}
	return "read-write"
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}
