package tailnet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/narrow"
)

// Entry is one machine that a person made a member of the tailnet. It is the
// daemon's own record, apart from the machine's spec: `up`, `reload` and
// `provision` never touch it, and a Vagrantfile can't write it.
type Entry struct {
	Env     string `json:"env"`
	Machine string `json:"machine"`
	// Instance is the identity of the machine that was enabled (Incus's
	// volatile.uuid): a machine made again under the same name has another one.
	Instance string `json:"instance"`
	// Label is the name that the machine's device asks the tailnet for (a DNS label made from the two names, see
	// narrow.DeviceLabel). It is chosen once, when the machine is enabled, and kept until it is taken off the list: a
	// device is never renamed because another machine was enabled or disabled.
	Label          string    `json:"label,omitempty"`
	IncomingOnly   bool      `json:"incoming_only,omitempty"`
	DNS            bool      `json:"dns"`
	SSH            bool      `json:"ssh,omitempty"`
	FollowRecreate bool      `json:"follow_recreate,omitempty"`
	EnabledAt      time.Time `json:"enabled_at"`
	// Funnel are the machine's open Funnel rules (funnel.go). They are for the machine as it was when a person opened them (FunnelRule.Instance),
	// never for one that is made again, and never carried by FollowRecreate.
	Funnel []FunnelRule `json:"funnel,omitempty"`
}

// EnvKey records that an environment has an auth key of its own. The key is not here: the host program keeps it (the daemon
// hands it over once and forgets it), and this is how the daemon knows that the program should have one.
type EnvKey struct {
	Env       string    `json:"env"`
	Ephemeral bool      `json:"ephemeral,omitempty"`
	SetAt     time.Time `json:"set_at"`
}

// EnvDefault is an environment's standing choice: a machine that appears in it (is made, or made again) is made a member with
// these settings. Seen is what the daemon has dealt with already, machine to instance, so that a machine that a person took off
// the tailnet is not put back, and a machine made again (another instance) is.
type EnvDefault struct {
	Env            string            `json:"env"`
	IncomingOnly   bool              `json:"incoming_only,omitempty"`
	DNS            bool              `json:"dns"`
	SSH            bool              `json:"ssh,omitempty"`
	FollowRecreate bool              `json:"follow_recreate,omitempty"`
	SetAt          time.Time         `json:"set_at"`
	Seen           map[string]string `json:"seen,omitempty"`
}

func (d EnvDefault) request() api.TailnetRequest {
	dns := d.DNS
	return api.TailnetRequest{IncomingOnly: d.IncomingOnly, DNS: &dns, SSH: d.SSH, FollowRecreate: d.FollowRecreate}
}

type fileFormat struct {
	Version     int          `json:"version"`
	Machines    []Entry      `json:"machines"`
	EnvKeys     []EnvKey     `json:"env_keys,omitempty"`
	EnvDefaults []EnvDefault `json:"env_defaults,omitempty"`
	// FunnelDeclines are the Vagrantfile asks that a person said no to.
	FunnelDeclines []FunnelDecline `json:"funnel_declines,omitempty"`
}

const fileVersion = 1

// load reads the file; a missing one is an empty list.
func load(path string) ([]Entry, error) {
	f, err := loadAll(path)
	return f.Machines, err
}

func loadAll(path string) (fileFormat, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileFormat{}, nil
	}
	if err != nil {
		return fileFormat{}, err
	}
	var f fileFormat
	if err := json.Unmarshal(b, &f); err != nil {
		return fileFormat{}, fmt.Errorf("%s: %w", path, err)
	}
	if f.Version != fileVersion {
		return fileFormat{}, fmt.Errorf("%s: version %d is not one this program knows (%d)", path, f.Version, fileVersion)
	}
	return f, nil
}

// persist replaces the file with the lists given and the service's other records; a crash leaves the old or the new one, never a torn one.
func (s *Service) persist(list []Entry, keys []EnvKey, defs []EnvDefault, declines ...[]FunnelDecline) error {
	d := s.declines
	if len(declines) > 0 {
		d = declines[0]
	}
	return saveFile(s.o.Path, fileFormat{Machines: list, EnvKeys: keys, EnvDefaults: defs, FunnelDeclines: d})
}

func saveFile(path string, f fileFormat) error {
	f.Version = fileVersion
	if f.Machines == nil {
		f.Machines = []Entry{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-tailnet-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// chooseLabel is the label for a machine that is being enabled. The plain label (narrow.DeviceLabel) is taken unless
// another entry of the list has it already, and then the label has the hash of the original names. An entry that is
// already on the list keeps what it has. What decides is what is stored, not the order in which things happen now: the
// machine that was enabled first has the plain label for as long as it is enabled, whatever is enabled or disabled
// after it, and after a restart.
func chooseLabel(list []Entry, env, machine string) string {
	taken := map[string]bool{}
	for _, e := range list {
		if e.Env == env && e.Machine == machine {
			if e.Label != "" {
				return e.Label
			}
			continue
		}
		if e.Label != "" {
			taken[e.Label] = true
		}
	}
	if l := narrow.DeviceLabel(env, machine); !taken[l] {
		return l
	}
	for n := 6; ; n += 2 {
		if l := narrow.DeviceLabelHashed(env, machine, n); !taken[l] {
			return l
		}
	}
}

// labelAll gives a label to each entry that has none (a list made before labels), in the order of the list, which is
// the order in which the machines were enabled.
func labelAll(list []Entry) {
	for i := range list {
		if list[i].Label == "" {
			list[i].Label = chooseLabel(list[:i], list[i].Env, list[i].Machine)
		}
	}
}
