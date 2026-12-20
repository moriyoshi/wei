package daemon

// The stores that logs.store names register themselves here; a build without these imports refuses the setting and names the kinds it has.
import (
	_ "github.com/moriyoshi/wei/internal/logstore/memstore"
	_ "github.com/moriyoshi/wei/internal/logstore/pluginstore"
)
