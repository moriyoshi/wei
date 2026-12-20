package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
)

// catalogPaths is implemented by a target whose daemon reads the administrator's catalog entries from a folder that the runner owns
// (the fake target). A real target reads /etc/wei/catalogs of its machine, which a scenario does not write.
type catalogPaths interface {
	// CatalogDir is the folder of the entries (one NAME.yaml, or one NAME/ with entry.yaml, for each).
	CatalogDir() string
}

func catalogBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "catalog_team_put", Usage: "catalog_team_put(files)", Needs: CapDaemonControl,
			Doc: "Fake target only: writes files into the folder of the administrator's catalog entries that the fake daemon reads when it starts (what /etc/wei/catalogs is on a real machine), and returns the folder's path. `files` maps a path inside the folder (`shop.yaml`, `tools/entry.yaml`, `tools/build.sh`) to its text; a path may not leave the folder. The daemon reads the folder once, at its start, so a scenario calls `daemon_restart()` after it. When the scenario ends the folder is emptied and the daemon is restarted, so that the next scenario starts with the built-in catalog alone.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var files starlark.Value
				if err := starlark.UnpackArgs("catalog_team_put", args, kwargs, "files", &files); err != nil {
					return nil, err
				}
				cp, ok := s.target.(catalogPaths)
				if !ok {
					return nil, errors.New("catalog_team_put works on the fake target only: a real daemon reads /etc/wei/catalogs of its machine")
				}
				g, err := fromStarlark(files)
				if err != nil {
					return nil, err
				}
				m, ok := g.(map[string]any)
				if !ok {
					return nil, errors.New("files is not a dict of path to text")
				}
				dir := cp.CatalogDir()
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, err
				}
				s.catalogCleanupOnce(dir)
				for rel, v := range m {
					text, ok := v.(string)
					if !ok {
						return nil, fmt.Errorf("%s: the text is not a string", rel)
					}
					clean := filepath.Clean(rel)
					if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
						return nil, fmt.Errorf("%q is not a path inside the folder", rel)
					}
					p := filepath.Join(dir, clean)
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						return nil, err
					}
					if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
						return nil, err
					}
				}
				return starlark.String(dir), nil
			}},
	}
}

// catalogCleanupOnce makes the end of the scenario empty the folder and restart the daemon, once.
func (s *Session) catalogCleanupOnce(dir string) {
	s.mu.Lock()
	for _, c := range s.cleanups {
		if c.what == "catalog_team_put" {
			s.mu.Unlock()
			return
		}
	}
	s.cleanups = append(s.cleanups, cleanup{what: "catalog_team_put", do: func(ctx context.Context) error {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		return s.target.DaemonRestart(ctx)
	}})
	s.mu.Unlock()
}
