package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// boxPluginsFile holds the plugins that boxes suggest (.agents/docs/design/box-plugin-suggestions.md): a JSON object from a box's name to the
// list of plugin names. A box is an image of Incus, which may be the person's own, so what we say of it is kept here and never written on the image.
const boxPluginsFile = "box-plugins.json"

// BoxSuggestions reads what people said boxes suggest: a name to a list. A box that has no entry has said nothing (a catalog box then takes its
// entry's suggestions); an entry with an empty list says "none". The returned map is the caller's.
func (s *Store) BoxSuggestions() (map[string][]string, error) {
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()
	return s.readBoxSuggestions()
}

func (s *Store) readBoxSuggestions() (map[string][]string, error) {
	data, err := os.ReadFile(filepath.Join(s.root, boxPluginsFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string][]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// SetBoxSuggestions records the plugins the box of this name suggests (a nil list is recorded as an empty one: "none").
func (s *Store) SetBoxSuggestions(box string, plugins []string) error {
	return s.changeBoxSuggestions(func(m map[string][]string) bool {
		if plugins == nil {
			plugins = []string{}
		}
		m[box] = append([]string{}, plugins...)
		return true
	})
}

// ForgetBoxSuggestions removes what was recorded for the box of this name (when no box of the name is left). It is not an error to have none.
func (s *Store) ForgetBoxSuggestions(box string) error {
	return s.changeBoxSuggestions(func(m map[string][]string) bool {
		if _, ok := m[box]; !ok {
			return false
		}
		delete(m, box)
		return true
	})
}

func (s *Store) changeBoxSuggestions(change func(map[string][]string) bool) error {
	s.suggestMu.Lock()
	defer s.suggestMu.Unlock()
	m, err := s.readBoxSuggestions()
	if err != nil {
		return err
	}
	if !change(m) {
		return nil
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.root, boxPluginsFile), append(data, '\n'))
}
