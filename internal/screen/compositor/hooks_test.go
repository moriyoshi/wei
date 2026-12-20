package compositor

import "runtime/debug"

func debugSetPanicOnFault(b bool) { debug.SetPanicOnFault(b) }
