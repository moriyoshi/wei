package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/moriyoshi/wei/api"
)

// record is what the daemon keeps of a plugin that is enabled in an environment (plugins.json in its state directory). A plugin that is off
// has no record. It is deliberately not in the environment's stored spec: a Vagrantfile does not turn a plugin on, a person does, and an
// `up` that replaces the spec leaves the plugin alone.
type record struct {
	// Accepted is the manifest hash the person confirmed.
	Accepted string `json:"accepted"`
	// Permissions are the permission ids the person accepted with that manifest (permission.go). The daemon refuses at run time anything the
	// plugin does that is not among them. A record made before the permissions existed has none, and is shown as needing review.
	Permissions []string          `json:"permissions,omitempty"`
	Config      map[string]string `json:"config,omitempty"`
	EnabledAt   time.Time         `json:"enabled_at"`
	// Image is the box image the daemon trusts for this plugin (boximage.go); nil for an embedded image, and until the first box is built.
	Image *imagePin `json:"image,omitempty"`
	// Package is the digest of the third-party package the record is for ("" for a built-in plugin); a record whose name is another plugin's now is
	// not applied to it. Machines is the scope the person accepted; DiskLimit whether the pool enforced the disk limits when it was turned on.
	Package   string              `json:"package,omitempty"`
	Machines  *api.PluginMachines `json:"machines,omitempty"`
	DiskLimit string              `json:"disk_limit,omitempty"`
	// Update is the package staged beside the one that runs (updates.go): nothing of it runs until a person accepts it. Previous is what the plugin
	// ran before its last update, which a rollback goes back to without a new acceptance.
	Update   *updateRec `json:"update,omitempty"`
	Previous *prevRec   `json:"previous,omitempty"`
}

// updateRec is a package staged beside the accepted one in an environment. The diff is made again from the two packages whenever it is shown.
type updateRec struct {
	Package  string    `json:"package"`
	StagedAt time.Time `json:"staged_at"`
}

// prevRec is what a person accepted for the package that ran before the last update.
type prevRec struct {
	Package     string              `json:"package"`
	Accepted    string              `json:"accepted"`
	Permissions []string            `json:"permissions,omitempty"`
	Machines    *api.PluginMachines `json:"machines,omitempty"`
	DiskLimit   string              `json:"disk_limit,omitempty"`
}

// proposals is what the Vagrantfile of an environment says about plugins (`config.wei.plugins`) and what a person did with it. A Vagrantfile
// never turns a plugin on: Listed are proposals, and Declined are the ones a person turned down (or turned off), which are not offered again
// while the Vagrantfile lists them.
type proposals struct {
	Listed   []string `json:"listed,omitempty"`
	Declined []string `json:"declined,omitempty"`
	// Pins are the packages the Vagrantfile pins, by the name it lists them under: the digest it means and the address it says (never fetched).
	Pins map[string]pin `json:"pins,omitempty"`
}

// pin is what a Vagrantfile says of a third-party package it proposes.
type pin struct {
	SHA256 string `json:"sha256"`
	URL    string `json:"url,omitempty"`
}

type stored struct {
	Version int `json:"version"`
	// Plugins is by environment, then by plugin name.
	Plugins map[string]map[string]*record `json:"plugins"`
	// Proposals is by environment.
	Proposals map[string]*proposals `json:"proposals,omitempty"`
	// Forgets is by environment, then by plugin name: the machines whose records a store plugin has still to delete (storecall.go).
	Forgets map[string]map[string][]forgetRec `json:"forgets,omitempty"`
}

const storeFile = "plugins.json"

// load reads the file; one that is not there is empty. A file that can't be read is an error: it is not replaced by an empty one.
func load(dir string) (stored, error) {
	st := stored{Version: 1, Plugins: map[string]map[string]*record{}, Proposals: map[string]*proposals{}}
	if dir == "" {
		return st, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, storeFile))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return stored{}, fmt.Errorf("%s: %w", storeFile, err)
	}
	if st.Plugins == nil {
		st.Plugins = map[string]map[string]*record{}
	}
	if st.Proposals == nil {
		st.Proposals = map[string]*proposals{}
	}
	return st, nil
}

func (st stored) save(dir string) error {
	if dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, storeFile+".*")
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
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, storeFile))
}

func (st stored) keys() [][2]string {
	var out [][2]string
	for env, ps := range st.Plugins {
		for name := range ps {
			out = append(out, [2]string{env, name})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out
}
