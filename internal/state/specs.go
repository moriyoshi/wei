package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
)

// StoredSpec is a spec as the CLI last sent it. It is stored unredacted;
// redaction happens when it is read through the API.
type StoredSpec struct {
	Name      string              `json:"name"`
	UpdatedAt time.Time           `json:"updated_at"`
	Spec      api.EnvironmentSpec `json:"spec"`
	// LaunchedFrom is set by a box launch, and only by one: it is not part of
	// the spec, so no client can write it. Destroying such an environment's
	// machine forgets the environment. PutSpec clears it.
	LaunchedFrom api.BoxName `json:"launched_from,omitempty"`
	// LaunchedBoxID is the id of the box that was clicked: the machine is
	// created from the image with that id, not from whatever the box's name
	// resolves to later (a name taken from an image server would fetch the
	// newest image, and fail offline). Set and cleared together with
	// LaunchedFrom.
	LaunchedBoxID string `json:"launched_box_id,omitempty"`
	// Choices are what people chose for machines of the environment, kept beside the
	// spec and not in it: a PUT of the spec (a Vagrantfile that says nothing about
	// them) leaves them as they are, and the spec says what the project wants.
	Choices map[string]MachineChoices `json:"choices,omitempty"`
}

// MachineChoices are a person's settings of one machine that the project's spec
// may also give.
type MachineChoices struct {
	// Logs: a person turned the machine's logs on (true) or off (false); nil is "no
	// choice", and the spec's value (or off) stands.
	Logs *bool `json:"logs,omitempty"`
	// LogsFromStart: when logs were turned on, read what the journal holds, not
	// only what comes after. It is used once, when nothing was stored yet.
	LogsFromStart bool `json:"logs_from_start,omitempty"`
	// Telemetry: a person turned the machine's OTLP receiver on (true) or off (false); nil is "no choice".
	Telemetry *bool `json:"telemetry,omitempty"`
}

// IsZero says whether there is no choice.
func (c MachineChoices) IsZero() bool { return c.Logs == nil && !c.LogsFromStart && c.Telemetry == nil }

func (s *Store) specPath(name string) (string, error) {
	if !api.ValidName(name) {
		return "", fmt.Errorf("state: invalid environment name %q", name)
	}
	return filepath.Join(s.root, "specs", name+".json"), nil
}

// PutSpec stores spec atomically (0600), replacing any earlier one. The
// replacement is an ordinary environment: it has no LaunchedFrom.
func (s *Store) PutSpec(name string, spec api.EnvironmentSpec, now time.Time) (StoredSpec, error) {
	s.specMu.Lock()
	defer s.specMu.Unlock()
	p, err := s.specPath(name)
	if err != nil {
		return StoredSpec{}, err
	}
	rec := StoredSpec{Name: name, UpdatedAt: now.UTC(), Spec: spec}
	// What people chose stays, for the machines that are still in the spec.
	if old, err := s.GetSpec(name); err == nil && len(old.Choices) > 0 {
		for _, m := range spec.Machines {
			if c, ok := old.Choices[string(m.Name)]; ok && !c.IsZero() {
				if rec.Choices == nil {
					rec.Choices = map[string]MachineChoices{}
				}
				rec.Choices[string(m.Name)] = c
			}
		}
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return StoredSpec{}, err
	}
	// Touch referenced uploads first so a collection that is running right
	// now can't remove one between the caller's existence check and our write.
	s.touchUploads(SpecUploads(spec), now)
	if err := writeFileAtomic(p, data); err != nil {
		return StoredSpec{}, fmt.Errorf("state: write spec: %w", err)
	}
	return rec, nil
}

// CreateSpec stores a launched environment's spec only if there is none, so
// that two launches of one name can't both win. ErrExists if there is one.
func (s *Store) CreateSpec(name string, spec api.EnvironmentSpec, from api.BoxName, boxID string, now time.Time) (StoredSpec, error) {
	s.specMu.Lock()
	defer s.specMu.Unlock()
	p, err := s.specPath(name)
	if err != nil {
		return StoredSpec{}, err
	}
	rec := StoredSpec{Name: name, UpdatedAt: now.UTC(), Spec: spec, LaunchedFrom: from, LaunchedBoxID: boxID}
	data, err := json.Marshal(rec)
	if err != nil {
		return StoredSpec{}, err
	}
	if err := writeFileNew(p, data); err != nil {
		if errors.Is(err, ErrExists) {
			return StoredSpec{}, err
		}
		return StoredSpec{}, fmt.Errorf("state: write spec: %w", err)
	}
	return rec, nil
}

// GetSpec loads a spec; ErrNotFound if there is none.
func (s *Store) GetSpec(name string) (StoredSpec, error) {
	p, err := s.specPath(name)
	if err != nil {
		return StoredSpec{}, ErrNotFound
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return StoredSpec{}, ErrNotFound
	}
	if err != nil {
		return StoredSpec{}, err
	}
	var rec StoredSpec
	if err := json.Unmarshal(data, &rec); err != nil {
		return StoredSpec{}, fmt.Errorf("state: corrupt spec %q: %w", name, err)
	}
	return rec, nil
}

// SetChoices changes what people chose for a machine of the environment, under the
// store's lock, without touching the spec or its time. ErrNotFound if there is
// no environment. change gets the current choices and returns the new ones; the
// result is stored only when it differs. It reports the choices after.
func (s *Store) SetChoices(name, machine string, change func(MachineChoices) MachineChoices) (MachineChoices, error) {
	s.specMu.Lock()
	defer s.specMu.Unlock()
	p, err := s.specPath(name)
	if err != nil {
		return MachineChoices{}, ErrNotFound
	}
	cur, err := s.GetSpec(name)
	if err != nil {
		return MachineChoices{}, err
	}
	was := cur.Choices[machine]
	now := change(was)
	if reflect.DeepEqual(was, now) {
		return now, nil
	}
	if now.IsZero() {
		delete(cur.Choices, machine)
	} else {
		if cur.Choices == nil {
			cur.Choices = map[string]MachineChoices{}
		}
		cur.Choices[machine] = now
	}
	data, err := json.Marshal(cur)
	if err != nil {
		return now, err
	}
	if err := writeFileAtomic(p, data); err != nil {
		return was, fmt.Errorf("state: write spec: %w", err)
	}
	return now, nil
}

// DeleteSpec removes a spec; ErrNotFound if there is none.
func (s *Store) DeleteSpec(name string) error {
	s.specMu.Lock()
	defer s.specMu.Unlock()
	p, err := s.specPath(name)
	if err != nil {
		return ErrNotFound
	}
	if err := os.Remove(p); errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	return syncDir(filepath.Dir(p))
}

// DeleteLaunchedSpec removes a spec only if it is still the launched record
// that the caller read: the check and the removal are one step under the
// store's lock, so a PUT in between (which makes the environment ordinary and
// brings a spec the caller never saw) is never deleted. It reports whether it
// deleted; ErrNotFound if there is no spec.
func (s *Store) DeleteLaunchedSpec(read StoredSpec) (bool, error) {
	s.specMu.Lock()
	defer s.specMu.Unlock()
	p, err := s.specPath(read.Name)
	if err != nil {
		return false, ErrNotFound
	}
	cur, err := s.GetSpec(read.Name)
	if err != nil {
		return false, err
	}
	if read.LaunchedFrom == "" || cur.LaunchedFrom != read.LaunchedFrom || cur.LaunchedBoxID != read.LaunchedBoxID || !cur.UpdatedAt.Equal(read.UpdatedAt) {
		return false, nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, syncDir(filepath.Dir(p))
}

// ListSpecs returns every readable spec, sorted by name. Specs that fail to
// load are reported in the error but don't hide the others, so one damaged
// file can't take the whole listing down.
func (s *Store) ListSpecs() ([]StoredSpec, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "specs"))
	if err != nil {
		return nil, err
	}
	var out []StoredSpec
	var errs []error
	for _, e := range entries {
		n, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		rec, err := s.GetSpec(n)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errors.Join(errs...)
}

// SpecUploads lists the uploads a spec refers to.
func SpecUploads(spec api.EnvironmentSpec) []string {
	var ids []string
	for _, m := range spec.Machines {
		for _, p := range m.Provisioners {
			switch {
			case p.File != nil:
				ids = append(ids, string(p.File.Upload))
			case p.Ansible != nil && p.Ansible.Upload != "":
				ids = append(ids, string(p.Ansible.Upload))
			}
		}
	}
	return ids
}
