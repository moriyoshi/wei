// Package spice is a small, dependency-free SPICE protocol library: link
// handshake, message headers, message structs with encode and decode for
// both the client side and the server side, image formats, and a keyboard
// scancode table.
//
// Constants and names follow the public SPICE protocol documentation and
// spice-native/src/wire/constants.rs of github.com/hyecompany/ararat-web.
//
// Ported in part from github.com/hyecompany/ararat-web (Apache-2.0),
// Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.
package spice

import "time"

const (
	Magic        uint32 = 0x51444552 // "REDQ"
	VersionMajor uint32 = 2
	VersionMinor uint32 = 2

	PubKeyBytes   = 162 // SubjectPublicKeyInfo DER of a 1024 bit RSA key
	TicketBytes   = 128 // RSA-1024 OAEP ciphertext
	LinkHeaderLen = 16

	// Limits applied when decoding data that is not trusted.
	MaxLinkMessage = 4096
	MaxMessageSize = 64 << 20 // one SPICE message body
	MaxCaps        = 64       // capability words per list
)

// Channel types.
const (
	ChannelMain      uint8 = 1
	ChannelDisplay   uint8 = 2
	ChannelInputs    uint8 = 3
	ChannelCursor    uint8 = 4
	ChannelPlayback  uint8 = 5
	ChannelRecord    uint8 = 6
	ChannelTunnel    uint8 = 7
	ChannelSmartcard uint8 = 8
	ChannelUSBRedir  uint8 = 9
	ChannelPort      uint8 = 10
	ChannelWebDAV    uint8 = 11
)

// Link result codes.
const (
	LinkOK                     uint32 = 0
	LinkErrError               uint32 = 1
	LinkErrInvalidMagic        uint32 = 2
	LinkErrInvalidData         uint32 = 3
	LinkErrVersionMismatch     uint32 = 4
	LinkErrNeedSecured         uint32 = 5
	LinkErrNeedUnsecured       uint32 = 6
	LinkErrPermissionDenied    uint32 = 7
	LinkErrBadConnectionID     uint32 = 8
	LinkErrChannelNotAvailable uint32 = 9
)

// Auth mechanisms.
const (
	AuthSpice uint32 = 1
	AuthSASL  uint32 = 2
)

// Common capabilities (bit numbers).
const (
	CommonCapProtocolAuthSelection = 0
	CommonCapAuthSpice             = 1
	CommonCapAuthSASL              = 2
	CommonCapMiniHeader            = 3
)

// Main channel capabilities.
const (
	MainCapSemiSeamlessMigrate  = 0
	MainCapNameAndUUID          = 1
	MainCapAgentConnectedTokens = 2
	MainCapSeamlessMigrate      = 3
)

// Display channel capabilities.
const (
	DisplayCapSizedStream        = 0
	DisplayCapMonitorsConfig     = 1
	DisplayCapCompositeV1        = 2 // reserved name: COMPOSITE
	DisplayCapA8Surface          = 3
	DisplayCapStreamReport       = 4
	DisplayCapLZ4Compression     = 5
	DisplayCapPrefCompression    = 6
	DisplayCapGLScanout          = 7
	DisplayCapMultiCodec         = 8
	DisplayCapCodecMJPEG         = 9
	DisplayCapCodecVP8           = 10
	DisplayCapCodecH264          = 11
	DisplayCapPrefVideoCodecType = 12
	DisplayCapCodecVP9           = 13
	DisplayCapCodecH265          = 14

	// DisplayCapLossyPicture (96) is private to this product, like the vdagent messages below. The SPICE protocol
	// has no capability for JPEG (a viewer is assumed to decode every image type it is sent), so a viewer that
	// decodes JPEG draws announces this bit, and a server that takes the Picture setting announces it too; the
	// server sends JPEG images only to a viewer with the bit, and the viewer sends MsgcDisplayPicture only to a
	// server with it. Bit 96 is in the fourth capability word, far from the bits SPICE has used (0 to 14).
	DisplayCapLossyPicture = 96
)

// Inputs / cursor have no capabilities we use.

// The channel of a virtual machine's character device (spicevmc: USB redirection is one of them, type 9). Its messages carry the raw bytes
// of the device's own protocol; data over a limit may come compressed (LZ4) when the client announces the capability.
const (
	MsgSpiceVMCData           uint16 = 101 // server to client
	MsgSpiceVMCCompressedData uint16 = 102
	MsgcSpiceVMCData          uint16 = 101 // client to server
	MsgcSpiceVMCCompressed    uint16 = 102

	SpiceVMCCapDataCompressLZ4 = 0
)

// Messages common to all channels, server to client.
const (
	MsgMigrate         uint16 = 1
	MsgMigrateData     uint16 = 2
	MsgSetAck          uint16 = 3
	MsgPing            uint16 = 4
	MsgWaitForChannels uint16 = 5
	MsgDisconnecting   uint16 = 6
	MsgNotify          uint16 = 7
	MsgList            uint16 = 8
)

// Messages common to all channels, client to server.
const (
	MsgcAckSync          uint16 = 1
	MsgcAck              uint16 = 2
	MsgcPong             uint16 = 3
	MsgcMigrateFlushMark uint16 = 4
	MsgcMigrateData      uint16 = 5
	MsgcDisconnecting    uint16 = 6
)

// Main channel, server to client.
const (
	MsgMainMigrateBegin         uint16 = 101
	MsgMainMigrateCancel        uint16 = 102
	MsgMainInit                 uint16 = 103
	MsgMainChannelsList         uint16 = 104
	MsgMainMouseMode            uint16 = 105
	MsgMainMultiMediaTime       uint16 = 106
	MsgMainAgentConnected       uint16 = 107
	MsgMainAgentDisconnected    uint16 = 108
	MsgMainAgentData            uint16 = 109
	MsgMainAgentToken           uint16 = 110
	MsgMainMigrateSwitchHost    uint16 = 111
	MsgMainMigrateEnd           uint16 = 112
	MsgMainName                 uint16 = 113
	MsgMainUUID                 uint16 = 114
	MsgMainAgentConnectedTokens uint16 = 115
)

// Main channel, client to server.
const (
	MsgcMainClientInfo          uint16 = 101
	MsgcMainMigrateConnected    uint16 = 102
	MsgcMainMigrateConnectError uint16 = 103
	MsgcMainAttachChannels      uint16 = 104
	MsgcMainMouseModeRequest    uint16 = 105
	MsgcMainAgentStart          uint16 = 106
	MsgcMainAgentData           uint16 = 107
	MsgcMainAgentToken          uint16 = 108
)

// Mouse modes.
const (
	MouseModeServer uint16 = 1
	MouseModeClient uint16 = 2
)

// Display channel, server to client.
const (
	MsgDisplayMode                 uint16 = 101
	MsgDisplayMark                 uint16 = 102
	MsgDisplayReset                uint16 = 103
	MsgDisplayCopyBits             uint16 = 104
	MsgDisplayInvalList            uint16 = 105
	MsgDisplayInvalAllPixmaps      uint16 = 106
	MsgDisplayInvalPalette         uint16 = 107
	MsgDisplayInvalAllPalettes     uint16 = 108
	MsgDisplayStreamCreate         uint16 = 122
	MsgDisplayStreamData           uint16 = 123
	MsgDisplayStreamClip           uint16 = 124
	MsgDisplayStreamDestroy        uint16 = 125
	MsgDisplayStreamDestroyAll     uint16 = 126
	MsgDisplayDrawFill             uint16 = 302
	MsgDisplayDrawOpaque           uint16 = 303
	MsgDisplayDrawCopy             uint16 = 304
	MsgDisplayDrawBlend            uint16 = 305
	MsgDisplayDrawBlackness        uint16 = 306
	MsgDisplayDrawWhiteness        uint16 = 307
	MsgDisplayDrawInvers           uint16 = 308
	MsgDisplayDrawRop3             uint16 = 309
	MsgDisplayDrawStroke           uint16 = 310
	MsgDisplayDrawText             uint16 = 311
	MsgDisplayDrawTransparent      uint16 = 312
	MsgDisplayDrawAlphaBlend       uint16 = 313
	MsgDisplaySurfaceCreate        uint16 = 314
	MsgDisplaySurfaceDestroy       uint16 = 315
	MsgDisplayStreamDataSized      uint16 = 316
	MsgDisplayMonitorsConfig       uint16 = 317
	MsgDisplayDrawComposite        uint16 = 318
	MsgDisplayStreamActivateReport uint16 = 319
	MsgDisplayGLScanoutUnix        uint16 = 320
	MsgDisplayGLDraw               uint16 = 321
)

// Display channel, client to server.
const (
	MsgcDisplayInit                    uint16 = 101
	MsgcDisplayStreamReport            uint16 = 102
	MsgcDisplayPreferredCompression    uint16 = 103
	MsgcDisplayGLDrawDone              uint16 = 104
	MsgcDisplayPreferredVideoCodecType uint16 = 105
	// MsgcDisplayPicture is private to this product (capability DisplayCapLossyPicture): u8 mode (PictureSharp,
	// PictureBalanced, PictureFast), u8 flags (PictureFlagResync: send the whole picture again, which a viewer
	// asks for after it dropped a draw it could not decode).
	MsgcDisplayPicture uint16 = 200
)

// Picture settings of MsgcDisplayPicture.
const (
	PictureSharp    uint8 = 0 // never lossy
	PictureBalanced uint8 = 1
	PictureFast     uint8 = 2

	PictureFlagResync uint8 = 1
)

// Image compression preferences (DisplayPreferredCompression).
const (
	ImageCompressionInvalid uint8 = 0
	ImageCompressionOff     uint8 = 1
	ImageCompressionAutoGlz uint8 = 2
	ImageCompressionAutoLz  uint8 = 3
	ImageCompressionQuic    uint8 = 4
	ImageCompressionGlz     uint8 = 5
	ImageCompressionLz      uint8 = 6
	ImageCompressionLz4     uint8 = 7
)

// Inputs channel, server to client.
const (
	MsgInputsInit           uint16 = 101
	MsgInputsKeyModifiers   uint16 = 102
	MsgInputsMouseMotionAck uint16 = 111
)

// Inputs channel, client to server.
const (
	MsgcInputsKeyDown       uint16 = 101
	MsgcInputsKeyUp         uint16 = 102
	MsgcInputsKeyModifiers  uint16 = 103
	MsgcInputsKeyScancode   uint16 = 104
	MsgcInputsMouseMotion   uint16 = 111
	MsgcInputsMousePosition uint16 = 112
	MsgcInputsMousePress    uint16 = 113
	MsgcInputsMouseRelease  uint16 = 114
)

// Cursor channel, server to client.
const (
	MsgCursorInit     uint16 = 101
	MsgCursorReset    uint16 = 102
	MsgCursorSet      uint16 = 103
	MsgCursorMove     uint16 = 104
	MsgCursorHide     uint16 = 105
	MsgCursorTrail    uint16 = 106
	MsgCursorInvalOne uint16 = 107
	MsgCursorInvalAll uint16 = 108
)

// Mouse buttons (the button id in press/release) and button state bits.
const (
	ButtonLeft   uint8 = 1
	ButtonMiddle uint8 = 2
	ButtonRight  uint8 = 3
	ButtonUp     uint8 = 4 // wheel
	ButtonDown   uint8 = 5
	ButtonSide   uint8 = 6
	ButtonExtra  uint8 = 7

	ButtonMaskLeft   uint16 = 1 << 0
	ButtonMaskMiddle uint16 = 1 << 1
	ButtonMaskRight  uint16 = 1 << 2
)

// Keyboard modifier (lock LED) bits.
const (
	ModScrollLock uint16 = 1 << 0
	ModNumLock    uint16 = 1 << 1
	ModCapsLock   uint16 = 1 << 2
)

// Clip types.
const (
	ClipNone  uint8 = 0
	ClipRects uint8 = 1
)

// Cursor flags and types.
const (
	CursorFlagNone      uint16 = 1 << 0
	CursorFlagCacheMe   uint16 = 1 << 1
	CursorFlagFromCache uint16 = 1 << 2

	CursorTypeAlpha   uint8 = 0
	CursorTypeMono    uint8 = 1
	CursorTypeColor1  uint8 = 2
	CursorTypeColor4  uint8 = 3
	CursorTypeColor8  uint8 = 4
	CursorTypeColor16 uint8 = 5
	CursorTypeColor24 uint8 = 6
	CursorTypeColor32 uint8 = 7
)

// Surface formats.
const (
	SurfaceFmt1A      uint32 = 1
	SurfaceFmt8A      uint32 = 8
	SurfaceFmt16_555  uint32 = 16
	SurfaceFmt32_xRGB uint32 = 32
	SurfaceFmt16_565  uint32 = 80
	SurfaceFmt32_ARGB uint32 = 96
)

const SurfaceFlagPrimary uint32 = 1 << 0

// Display resources for InvalList.
const ResourceTypePixmap uint8 = 1

// Notify severities.
const (
	NotifyInfo  uint32 = 0
	NotifyWarn  uint32 = 1
	NotifyError uint32 = 2
)

// Agent protocol (VD agent) constants.
const (
	AgentProtocol                uint32 = 1
	AgentMaxData                        = 2048
	AgentMsgMouseState           uint32 = 1
	AgentMsgMonitorsConfig       uint32 = 2
	AgentMsgReply                uint32 = 3
	AgentMsgClipboard            uint32 = 4
	AgentMsgDisplayConfig        uint32 = 5
	AgentMsgAnnounceCapabilities uint32 = 6
	AgentMsgClipboardGrab        uint32 = 7
	AgentMsgClipboardRequest     uint32 = 8
	AgentMsgClipboardRelease     uint32 = 9
	AgentMsgMaxClipboard         uint32 = 15

	// Capability bit numbers, from the order of VD_AGENT_CAP_* in the public
	// spice-protocol header (BSD-3-Clause). The trial had the last two wrong.
	AgentCapMouseState             = 0
	AgentCapMonitorsConfig         = 1
	AgentCapReply                  = 2
	AgentCapClipboard              = 3
	AgentCapDisplayConfig          = 4
	AgentCapClipboardByDemand      = 5
	AgentCapClipboardSelection     = 6
	AgentCapSparseMonitors         = 7
	AgentCapGuestLineEndLF         = 8
	AgentCapGuestLineEndCRLF       = 9
	AgentCapMaxClipboard           = 10
	AgentCapAudioVolumeSync        = 11
	AgentCapMonitorsConfigPosition = 12
	AgentCapFileXferDisabled       = 13

	// AgentCapTextInput is private to this product: both sides announce it
	// before the text-input messages below are used.
	AgentCapTextInput = 48
	// AgentCapTextOrder (49) is used on top of 48, when both sides announce both: text messages carry the number of
	// key events sent before them, and the guest acknowledges commits (AgentMsgTextAck), so that keys and text,
	// which travel on two connections, are applied in the order the person gave them.
	AgentCapTextOrder = 49
	// AgentCapResizeHint (50) is private to this product, announced by a guest agent that applies the screen size it
	// is told in AgentMsgResizeHint. QEMU hands a monitors config of a virtio-gpu machine to the device itself and
	// not to the agent (the guest driver then accepts the size and nothing applies it), so the viewer also tells the
	// agent the size, in a message that QEMU passes on untouched.
	AgentCapResizeHint = 50

	// Clipboard data types (VD_AGENT_CLIPBOARD_*). Only UTF-8 text is used.
	ClipboardNone     uint32 = 0
	ClipboardUTF8Text uint32 = 1

	// Private vdagent message types of this product (text input, desktop screens only).
	AgentMsgTextPreedit    uint32 = 0x49500001 // client to guest: int32 begin, int32 end, UTF-8
	AgentMsgTextCommit     uint32 = 0x49500002 // client to guest: UTF-8
	AgentMsgTextCursorRect uint32 = 0x49500003 // guest to client: u32 enabled, i32 x, y, w, h
	AgentMsgResizeHint     uint32 = 0x49500005 // client to guest (cap 50): u32 width, u32 height
	AgentMsgTextAck        uint32 = 0x49500004 // guest to client (cap 49): u32 number of preedit and commit messages dealt with so far

	// TextOrderWait is the longest either side holds something back for the other (cap 49).
	TextOrderWait = 250 * time.Millisecond

	// MaxTextInput is the most bytes of text in a preedit or a commit.
	MaxTextInput = 4000
	// MaxClipboardText is the most bytes of clipboard text that is sent or accepted.
	MaxClipboardText = 1 << 20
)
