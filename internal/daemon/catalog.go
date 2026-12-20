package daemon

import "github.com/moriyoshi/wei/internal/catalog"

// catalogSet reads the catalog the engine builds from: the built-in entries and the administrator's own, from Options.CatalogDir. An
// entry that doesn't load is left out and the log names its file and the field, once, at start; the others load.
func (d *Daemon) catalogSet() *catalog.Set {
	s := catalog.WithTeam(d.opts.CatalogDir)
	team := 0
	for _, e := range s.Entries() {
		if e.Team {
			team++
		}
	}
	if d.opts.CatalogDir != "" && (team > 0 || len(s.Problems()) > 0) {
		d.log.Info("the administrator's catalog entries were read", "dir", d.opts.CatalogDir, "entries", team)
	}
	for _, p := range s.Problems() {
		if p.Origin == catalog.BuiltinOrigin {
			continue
		}
		d.log.Warn("a catalog entry was left out", "path", p.Path, "dir", p.Origin, "field", p.Pointer, "reason", p.Reason)
	}
	return s
}
