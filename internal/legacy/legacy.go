// Package legacy holds the names the product had before it was called wei
// (its working name was incus-provision), and the one place that translates
// them. Nothing else in the tree should spell the old name: installs that
// were made with it keep working because this package knows how to read,
// move and rewrite what they left behind (see .agents/docs/packaging.md,
// "Renamed from incus-provision").
package legacy

import "strings"

// Names of the host.
const (
	Name         = "incus-provision"
	ConfigDir    = "/etc/incus-provision"
	StateDir     = "/var/lib/incus-provision"
	RunDir       = "/run/incus-provision"
	DaemonUnit   = "incus-provisiond.service"
	LogsStateDir = "/var/lib/incus-provision-logd"
	// TailscaleStateDir and StorageStateDir are the state of the Tailscale
	// host program and of the WSL image's pool mount.
	TailscaleStateDir = "/var/lib/incus-provision-tailscale"
	StorageStateDir   = "/var/lib/incus-provision-storage"
	// IncusOSMarker is the file in /var/lib/incus-os that said "we made this
	// folder" (hostcheck).
	IncusOSMarker = ".incus-provision"
	// APIPrefix was the API's path prefix.
	APIPrefix = "/provision/1.0"
)

// Incus object labels.
const (
	// ConfigKeyPrefix prefixed every key the daemon kept on an instance or a
	// network ("user.provision.managed").
	ConfigKeyPrefix = "user.provision."
	// BootstrapKey marked the bridge the bootstrap made.
	BootstrapKey = "user.incus-provision.bootstrap"

	newPrefix       = "user.wei."
	newBootstrapKey = "user.wei.bootstrap"
)

// ConvertKey returns the key a label of the old name has now, and whether k
// was a label of the old name.
func ConvertKey(k string) (string, bool) {
	switch {
	case k == BootstrapKey:
		return newBootstrapKey, true
	case strings.HasPrefix(k, ConfigKeyPrefix):
		return newPrefix + k[len(ConfigKeyPrefix):], true
	}
	return k, false
}

// IsLabel reports whether k is a label of the old name.
func IsLabel(k string) bool {
	_, ok := ConvertKey(k)
	return ok
}

// HasLabels reports whether cfg has a key of the old name.
func HasLabels(cfg map[string]string) bool {
	for k := range cfg {
		if IsLabel(k) {
			return true
		}
	}
	return false
}

// Adopt returns cfg with the keys of the old name moved to the new ones, and
// whether anything moved. A key that exists under both names keeps the new
// name's value (the old one is a leftover). cfg itself is not changed; with
// nothing to move it is returned as it is.
func Adopt(cfg map[string]string) (map[string]string, bool) {
	if !HasLabels(cfg) {
		return cfg, false
	}
	out := make(map[string]string, len(cfg))
	for k, v := range cfg {
		if !IsLabel(k) {
			out[k] = v
		}
	}
	for k, v := range cfg {
		if nk, ok := ConvertKey(k); ok {
			if _, have := out[nk]; !have {
				out[nk] = v
			}
		}
	}
	return out, true
}

// IsLegacyAPIPath reports whether an URL path is under the API's old prefix.
func IsLegacyAPIPath(p string) bool {
	return p == APIPrefix || strings.HasPrefix(p, APIPrefix+"/")
}

// APIMovedMessage is the answer (404) to a request under the old API prefix.
// Nothing was released under it, so there is no redirect and no alias: a
// client is told where the API is and has to be changed.
const APIMovedMessage = "this API is not at /provision/1.0 any more: the product was renamed to wei and the API is at /wei/1.0 now; update the client (the command line, the web UI and the MCP server of this version already use it)"
