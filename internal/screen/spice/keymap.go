package spice

// Keyboard: SPICE sends PC XT (set 1) scancodes. KeyboardEvent.code names
// physical keys, so the layout of the guest (US, JIS) decides what a key
// types: the client sends the same scancode for the same key.

// Extended scancodes (E0 prefix) are stored as 0x100|code.
const ext = 0x100

var codeToScancode = map[string]uint16{
	"Escape": 0x01, "Digit1": 0x02, "Digit2": 0x03, "Digit3": 0x04, "Digit4": 0x05,
	"Digit5": 0x06, "Digit6": 0x07, "Digit7": 0x08, "Digit8": 0x09, "Digit9": 0x0A,
	"Digit0": 0x0B, "Minus": 0x0C, "Equal": 0x0D, "Backspace": 0x0E, "Tab": 0x0F,
	"KeyQ": 0x10, "KeyW": 0x11, "KeyE": 0x12, "KeyR": 0x13, "KeyT": 0x14, "KeyY": 0x15,
	"KeyU": 0x16, "KeyI": 0x17, "KeyO": 0x18, "KeyP": 0x19, "BracketLeft": 0x1A,
	"BracketRight": 0x1B, "Enter": 0x1C, "ControlLeft": 0x1D, "KeyA": 0x1E, "KeyS": 0x1F,
	"KeyD": 0x20, "KeyF": 0x21, "KeyG": 0x22, "KeyH": 0x23, "KeyJ": 0x24, "KeyK": 0x25,
	"KeyL": 0x26, "Semicolon": 0x27, "Quote": 0x28, "Backquote": 0x29, "ShiftLeft": 0x2A,
	"Backslash": 0x2B, "KeyZ": 0x2C, "KeyX": 0x2D, "KeyC": 0x2E, "KeyV": 0x2F, "KeyB": 0x30,
	"KeyN": 0x31, "KeyM": 0x32, "Comma": 0x33, "Period": 0x34, "Slash": 0x35,
	"ShiftRight": 0x36, "NumpadMultiply": 0x37, "AltLeft": 0x38, "Space": 0x39,
	"CapsLock": 0x3A, "F1": 0x3B, "F2": 0x3C, "F3": 0x3D, "F4": 0x3E, "F5": 0x3F,
	"F6": 0x40, "F7": 0x41, "F8": 0x42, "F9": 0x43, "F10": 0x44, "NumLock": 0x45,
	"ScrollLock": 0x46, "Numpad7": 0x47, "Numpad8": 0x48, "Numpad9": 0x49,
	"NumpadSubtract": 0x4A, "Numpad4": 0x4B, "Numpad5": 0x4C, "Numpad6": 0x4D,
	"NumpadAdd": 0x4E, "Numpad1": 0x4F, "Numpad2": 0x50, "Numpad3": 0x51,
	"Numpad0": 0x52, "NumpadDecimal": 0x53, "IntlBackslash": 0x56, "F11": 0x57,
	"F12": 0x58, "NumpadEqual": 0x59,
	"F13": 0x64, "F14": 0x65, "F15": 0x66,
	// Japanese keyboard keys.
	"KanaMode": 0x70, "IntlRo": 0x73, "Convert": 0x79, "NonConvert": 0x7B,
	"IntlYen": 0x7D, "NumpadComma": 0x7E,
	// Korean: Lang1 = Hangul, Lang2 = Hanja.
	"Lang1": 0x72, "Lang2": 0x71,
	// Extended keys.
	"NumpadEnter": ext | 0x1C, "ControlRight": ext | 0x1D, "NumpadDivide": ext | 0x35,
	"PrintScreen": ext | 0x37, "AltRight": ext | 0x38, "Home": ext | 0x47,
	"ArrowUp": ext | 0x48, "PageUp": ext | 0x49, "ArrowLeft": ext | 0x4B,
	"ArrowRight": ext | 0x4D, "End": ext | 0x4F, "ArrowDown": ext | 0x50,
	"PageDown": ext | 0x51, "Insert": ext | 0x52, "Delete": ext | 0x53,
	"MetaLeft": ext | 0x5B, "MetaRight": ext | 0x5C, "ContextMenu": ext | 0x5D,
	"OSLeft": ext | 0x5B, "OSRight": ext | 0x5C,
	"AudioVolumeMute": ext | 0x20, "AudioVolumeDown": ext | 0x2E, "AudioVolumeUp": ext | 0x30,
}

// pauseScancode is a pseudo scancode for the Pause key (E1 1D 45).
const pauseScancode = 0x200

// Scancode returns the scancode of a KeyboardEvent.code value.
func Scancode(code string) (uint16, bool) {
	if code == "Pause" {
		return pauseScancode, true
	}
	sc, ok := codeToScancode[code]
	return sc, ok
}

// KeyDownCode returns the value for the inputs KeyDown message.
func KeyDownCode(sc uint16) uint32 {
	switch {
	case sc == pauseScancode:
		return 0xE1 | 0x1D<<8 | 0x45<<16
	case sc >= ext:
		return 0xE0 | uint32(sc&0xFF)<<8
	}
	return uint32(sc)
}

// KeyUpCode returns the value for the inputs KeyUp message (break code).
func KeyUpCode(sc uint16) uint32 {
	switch {
	case sc == pauseScancode:
		return 0xE1 | 0x9D<<8 | 0xC5<<16
	case sc >= ext:
		return 0xE0 | uint32(sc&0xFF|0x80)<<8
	}
	return uint32(sc | 0x80)
}
