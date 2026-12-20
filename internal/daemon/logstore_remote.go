package daemon

// The store program of the packages (logs.store: remote) registers itself here; a build without this import
// refuses that setting and names the kinds it has.
import (
	_ "github.com/moriyoshi/wei/internal/logstore/memstore"
	_ "github.com/moriyoshi/wei/internal/logstore/remote"
)
