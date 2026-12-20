package wl

// WlDataSourceTargetNone sends wl_data_source.target with a null mime type
// (the generated function cannot send a null string).
func WlDataSourceTargetNone(self *Resource) {
	e := self.newEvent(0)
	e.Uint(0)
	self.Client.send(e)
}
