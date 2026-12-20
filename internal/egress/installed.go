package egress

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// The machines that were given an environment's CA, kept so that it is taken out when it is not wanted any more (no rule inspects, or the plugin is off), even
// after a restart of the daemon, and when a machine leaves isolation. It holds no key and no certificate: the CA is the plugin's. There is one list for each
// of the two CAs: the inspection CA (egress-ca-machines.json) and the environment CA (egress-env-ca-machines.json).

const (
	installedFile    = "egress-ca-machines.json"
	installedEnvFile = "egress-env-ca-machines.json"
)

// legacyCAFile is where the daemon kept its own CA before inspection moved to the plugin (egress-ca.json): it held the CA's key. It is read
// once, for the list of machines that have that CA (they are given the plugin's root in its place, under the same label), and removed.
const legacyCAFile = "egress-ca.json"

type installedData struct {
	Version  int                 `json:"version"`
	Machines map[string][]string `json:"machines"`
}

type installedStore struct {
	mu        sync.Mutex
	path      string
	installed map[string][]string
}

// openInstalled reads the list in dir (empty: nothing is kept), and takes over the machines of a legacy egress-ca.json, which it removes.
// migrated says how many machines it took over.
func openInstalled(dir string) (s *installedStore, migrated int, err error) {
	return openInstalledIn(dir, installedFile, true)
}

// openInstalledIn reads the list of a file; legacy says that the old egress-ca.json is taken over (only the inspection CA's list has one).
func openInstalledIn(dir, file string, legacy bool) (s *installedStore, migrated int, err error) {
	s = &installedStore{installed: map[string][]string{}}
	var damaged error
	if dir == "" {
		return s, 0, nil
	}
	s.path = pathJoin(dir, file)
	b, rerr := os.ReadFile(s.path)
	switch {
	case rerr == nil:
		var d installedData
		if jerr := json.Unmarshal(b, &d); jerr != nil {
			_ = os.Rename(s.path, s.path+".damaged")
			damaged = fmt.Errorf("%s is damaged and was moved to %s.damaged", s.path, s.path)
		} else if d.Machines != nil {
			s.installed = d.Machines
		}
	case !errors.Is(rerr, os.ErrNotExist):
		return s, 0, rerr
	}
	if !legacy {
		return s, 0, damaged
	}
	legacyPath := pathJoin(dir, legacyCAFile)
	lb, lerr := os.ReadFile(legacyPath)
	if lerr != nil {
		return s, 0, damaged
	}
	var old struct {
		CAs map[string]struct {
			Installed []string `json:"installed"`
		} `json:"cas"`
	}
	if json.Unmarshal(lb, &old) == nil {
		for env, e := range old.CAs {
			for _, m := range e.Installed {
				if !s.has(env, m) {
					s.installed[env] = append(s.installed[env], m)
					migrated++
				}
			}
			sort.Strings(s.installed[env])
		}
	}
	if serr := s.saveLocked(); serr != nil {
		return s, 0, serr // the old file stays until the new one is kept
	}
	if rerr := os.Remove(legacyPath); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return s, migrated, rerr
	}
	return s, migrated, damaged
}

func (s *installedStore) has(env, machine string) bool {
	for _, m := range s.installed[env] {
		if m == machine {
			return true
		}
	}
	return false
}

func (s *installedStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	d := installedData{Version: 1, Machines: map[string][]string{}}
	for env, ms := range s.installed {
		if len(ms) > 0 {
			d.Machines[env] = ms
		}
	}
	b, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// MarkInstalled records that the CA was put in a machine (or, with false, that it was taken out).
func (s *installedStore) MarkInstalled(env, machine string, in bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.installed[env]
	has := s.has(env, machine)
	switch {
	case in && !has:
		s.installed[env] = append(cur, machine)
		sort.Strings(s.installed[env])
	case !in && has:
		var keep []string
		for _, m := range cur {
			if m != machine {
				keep = append(keep, m)
			}
		}
		if len(keep) == 0 {
			delete(s.installed, env)
		} else {
			s.installed[env] = keep
		}
	default:
		return
	}
	_ = s.saveLocked()
}

func (s *installedStore) isInstalled(env, machine string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.has(env, machine)
}

// Installed lists "env", "machine" of the machines that were given a CA.
func (s *installedStore) Installed() [][2]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][2]string
	for env, ms := range s.installed {
		for _, m := range ms {
			out = append(out, [2]string{env, m})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0]+"\x00"+out[i][1] < out[j][0]+"\x00"+out[j][1] })
	return out
}
