package agentupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/embedded"
)

// EmbeddedSource serves the agents embedded in this daemon and the manifest made with them. The manifest is only given when
// every program it lists is the embedded one (a build that put another program next to an old manifest serves nothing).
type EmbeddedSource struct {
	once sync.Once
	err  error
}

func (s *EmbeddedSource) check() error {
	s.once.Do(func() {
		mb, _, err := embedded.Manifest()
		if err != nil {
			s.err = err
			return
		}
		m, err := decode(mb)
		if err != nil {
			s.err = err
			return
		}
		for _, e := range m.Agents {
			os := api.OSLinux
			if e.OS == "windows" {
				os = api.OSWindows
			}
			if embedded.FileFor(os) != e.File {
				s.err = fmt.Errorf("the manifest lists %s, which is not an embedded agent", e.File)
				return
			}
			b, err := embedded.BinaryFor(os)
			if err != nil {
				s.err = err
				return
			}
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != e.SHA256 || int64(len(b)) != e.Size {
				s.err = fmt.Errorf("the manifest does not match the embedded %s (the agent was built again without its manifest)", e.File)
				return
			}
		}
	})
	return s.err
}

func (s *EmbeddedSource) Manifest() ([]byte, []byte, error) {
	if err := s.check(); err != nil {
		return nil, nil, err
	}
	return embedded.Manifest()
}

func (s *EmbeddedSource) File(name string) ([]byte, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	switch name {
	case embedded.FileName:
		return embedded.BinaryFor(api.OSLinux)
	case embedded.FileNameWindows:
		return embedded.BinaryFor(api.OSWindows)
	}
	return nil, fmt.Errorf("no such program %q", name)
}
