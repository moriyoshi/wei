package gossipremote

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/moriyoshi/wei/api"
)

// What the daemon keeps of the environments' Gossip remotes (gossip-remotes.json in its state directory, 0600). It has no secret: a remote's credential is
// in the egress service's secrets file, under the id of the rule the daemon made for the remote, and nowhere else.

const storeFile = "gossip-remotes.json"

type remote struct {
	Spec       api.GossipRemoteSpec `json:"spec"`
	Credential api.GossipCredential `json:"credential"`
	// Source is person or vagrantfile.
	Source    string             `json:"source"`
	CreatedAt time.Time          `json:"created_at"`
	LastFetch *api.GossipFetched `json:"last_fetch,omitempty"`
}

type envState struct {
	Remotes map[string]*remote `json:"remotes,omitempty"`
	// Proposed is what the environment's Vagrantfile last said (the spec's `gossip.remotes`), as it said it.
	Proposed []api.GossipRemoteSpec `json:"proposed,omitempty"`
	// Declined is the digest of the proposal a person turned down, by the remote's name.
	Declined map[string]string `json:"declined,omitempty"`
	// Pushes are the environment's pushes, oldest first (the last api.MaxGossipPushKept; the permanent record is the change log). They hold no secret.
	Pushes []*pushRec `json:"pushes,omitempty"`
}

type stored struct {
	Version int                  `json:"version"`
	Envs    map[string]*envState `json:"environments"`
}

func load(dir string) (stored, error) {
	st := stored{Version: 1, Envs: map[string]*envState{}}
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
	if st.Envs == nil {
		st.Envs = map[string]*envState{}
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
