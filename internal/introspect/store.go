package introspect

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/moriyoshi/wei/api"
)

// storedGrant is a person's grant as it is kept.
type storedGrant struct {
	api.IntrospectionGrant
	By string    `json:"by,omitempty"`
	At time.Time `json:"at,omitzero"`
}

// record is what the service keeps for one machine (by name: it outlives the instance, as a person's choice about the machine does).
type record struct {
	// Endpoint is a person's say on the endpoint: nil goes by the Vagrantfile.
	Endpoint *bool         `json:"endpoint,omitempty"`
	Grants   []storedGrant `json:"grants,omitempty"`
	// Declined are the ids of proposals that a person declined; Denied the keys of the Vagrantfile's requests that a person revoked
	// while the daemon honors them.
	Declined []string `json:"declined,omitempty"`
	Denied   []string `json:"denied,omitempty"`
}

type fileFormat struct {
	Version  int               `json:"version"`
	Machines map[string]record `json:"machines"`
}

const storeFile = "introspection.json"

func loadRecords(dir string) (map[string]record, error) {
	if dir == "" {
		return map[string]record{}, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, storeFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]record{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f fileFormat
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Machines == nil {
		f.Machines = map[string]record{}
	}
	return f.Machines, nil
}

func saveRecords(dir string, recs map[string]record) error {
	if dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(fileFormat{Version: 1, Machines: recs}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, storeFile+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(dir, storeFile))
}
