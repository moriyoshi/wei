//go:build windows

package guest

import (
	"fmt"
	"unsafe"
)

// The screen size, in the helper (windesk_display.go says what is asked and
// why). ChangeDisplaySettingsEx without CDS_UPDATEREGISTRY changes the size for
// this session only, so a machine that is restarted comes back as it was set
// up, and a console that asks again gets what it asks.

var (
	procEnumDisplaySettingsW       = user32.NewProc("EnumDisplaySettingsW")
	procChangeDisplaySettingsExW   = user32.NewProc("ChangeDisplaySettingsExW")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
)

const (
	enumCurrentSettings = ^uintptr(0) // (DWORD)-1
	dmPelsWidth         = 0x00080000
	dmPelsHeight        = 0x00100000
	cdsTest             = 0x00000002
	dispChangeOK        = 0
	maxDisplayModes     = 4096
)

// devMode is DEVMODEW (220 bytes) with the unions as the display variant.
type devMode struct {
	DeviceName         [32]uint16
	SpecVersion        uint16
	DriverVersion      uint16
	Size               uint16
	DriverExtra        uint16
	Fields             uint32
	PositionX          int32
	PositionY          int32
	DisplayOrientation uint32
	DisplayFixedOutput uint32
	Color              int16
	Duplex             int16
	YResolution        int16
	TTOption           int16
	Collate            int16
	FormName           [32]uint16
	LogPixels          uint16
	BitsPerPel         uint32
	PelsWidth          uint32
	PelsHeight         uint32
	DisplayFlags       uint32
	DisplayFrequency   uint32
	ICMMethod          uint32
	ICMIntent          uint32
	MediaType          uint32
	DitherType         uint32
	Reserved1          uint32
	Reserved2          uint32
	PanningWidth       uint32
	PanningHeight      uint32
}

// DEVMODEW is 220 bytes: a build that disagrees fails here.
var _ [220 - unsafe.Sizeof(devMode{})]byte
var _ [unsafe.Sizeof(devMode{}) - 220]byte

func newDevMode() devMode {
	var d devMode
	d.Size = uint16(unsafe.Sizeof(d))
	return d
}

func (s *realSys) DisplayModes() ([]displayMode, error) {
	cur := newDevMode()
	if r, _, _ := procEnumDisplaySettingsW.Call(0, enumCurrentSettings, uintptr(unsafe.Pointer(&cur))); r == 0 {
		return nil, fmt.Errorf("the display's current mode can't be read")
	}
	seen := map[displayMode]bool{}
	var out []displayMode
	for i := 0; i < maxDisplayModes; i++ {
		d := newDevMode()
		if r, _, _ := procEnumDisplaySettingsW.Call(0, uintptr(i), uintptr(unsafe.Pointer(&d))); r == 0 {
			break
		}
		if d.BitsPerPel != cur.BitsPerPel {
			continue
		}
		m := displayMode{int(d.PelsWidth), int(d.PelsHeight)}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *realSys) SetMode(w, h int, test bool) error {
	d := newDevMode()
	if r, _, _ := procEnumDisplaySettingsW.Call(0, enumCurrentSettings, uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("the display's current mode can't be read")
	}
	d.PelsWidth, d.PelsHeight = uint32(w), uint32(h)
	d.Fields = dmPelsWidth | dmPelsHeight
	var flags uintptr
	if test {
		flags = cdsTest
	}
	r, _, _ := procChangeDisplaySettingsExW.Call(0, uintptr(unsafe.Pointer(&d)), 0, flags, 0)
	if int32(r) != dispChangeOK {
		return fmt.Errorf("ChangeDisplaySettingsEx: code %d for %dx%d", int32(r), w, h)
	}
	return nil
}

func (s *realSys) ClipSeq() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}
