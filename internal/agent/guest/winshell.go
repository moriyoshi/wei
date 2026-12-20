package guest

// shellExecuteInfo is SHELLEXECUTEINFOW (112 bytes on 64-bit Windows). It is
// here, without a build tag, so that a test checks its size and offsets.
type shellExecuteInfo struct {
	Size       uint32
	Mask       uint32
	Hwnd       uintptr
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	InstApp    uintptr
	IDList     uintptr
	Class      *uint16
	KeyClass   uintptr
	HotKey     uint32
	IconOrMon  uintptr
	Process    uintptr
}
