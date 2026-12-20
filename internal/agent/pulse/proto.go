// Package pulse is a small sound server for the desktop, in pure Go. It speaks the native protocol of PulseAudio (the one libpulse
// speaks, and the one pipewire-pulse offers), so that programs which play sound need nothing installed; it mixes what they play into
// 48 kHz stereo 16-bit chunks of 20 ms and hands them to a listener (the desktop's SPICE playback channel).
//
// What is supported, what is not and where the wire format comes from: .agents/docs/design/screen-audio.md.
package pulse

// Commands, in the order of pulsecore/native-common.h (protocol version 35).
const (
	cmdError                   = 0
	cmdTimeout                 = 1
	cmdReply                   = 2
	cmdCreatePlaybackStream    = 3
	cmdDeletePlaybackStream    = 4
	cmdCreateRecordStream      = 5
	cmdDeleteRecordStream      = 6
	cmdExit                    = 7
	cmdAuth                    = 8
	cmdSetClientName           = 9
	cmdLookupSink              = 10
	cmdLookupSource            = 11
	cmdDrainPlaybackStream     = 12
	cmdStat                    = 13
	cmdGetPlaybackLatency      = 14
	cmdCreateUploadStream      = 15
	cmdDeleteUploadStream      = 16
	cmdFinishUploadStream      = 17
	cmdPlaySample              = 18
	cmdRemoveSample            = 19
	cmdGetServerInfo           = 20
	cmdGetSinkInfo             = 21
	cmdGetSinkInfoList         = 22
	cmdGetSourceInfo           = 23
	cmdGetSourceInfoList       = 24
	cmdGetModuleInfo           = 25
	cmdGetModuleInfoList       = 26
	cmdGetClientInfo           = 27
	cmdGetClientInfoList       = 28
	cmdGetSinkInputInfo        = 29
	cmdGetSinkInputInfoList    = 30
	cmdGetSourceOutputInfo     = 31
	cmdGetSourceOutputInfoList = 32
	cmdGetSampleInfo           = 33
	cmdGetSampleInfoList       = 34
	cmdSubscribe               = 35
	cmdSetSinkVolume           = 36
	cmdSetSinkInputVolume      = 37
	cmdSetSourceVolume         = 38
	cmdSetSinkMute             = 39
	cmdSetSourceMute           = 40
	cmdCorkPlaybackStream      = 41
	cmdFlushPlaybackStream     = 42
	cmdTriggerPlaybackStream   = 43
	cmdSetDefaultSink          = 44
	cmdSetDefaultSource        = 45
	cmdSetPlaybackStreamName   = 46
	cmdSetRecordStreamName     = 47
	cmdKillClient              = 48
	cmdKillSinkInput           = 49
	cmdKillSourceOutput        = 50
	cmdLoadModule              = 51
	cmdUnloadModule            = 52
	// 53..56 are obsolete (autoload)
	cmdGetRecordLatency      = 57
	cmdCorkRecordStream      = 58
	cmdFlushRecordStream     = 59
	cmdPrebufPlaybackStream  = 60
	cmdRequest               = 61
	cmdOverflow              = 62
	cmdUnderflow             = 63
	cmdPlaybackStreamKilled  = 64
	cmdRecordStreamKilled    = 65
	cmdSubscribeEvent        = 66
	cmdMoveSinkInput         = 67
	cmdMoveSourceOutput      = 68
	cmdSetSinkInputMute      = 69
	cmdSuspendSink           = 70
	cmdSuspendSource         = 71
	cmdSetPlaybackBufferAttr = 72
	cmdSetRecordBufferAttr   = 73
	cmdUpdatePlaybackRate    = 74
	cmdUpdateRecordRate      = 75
	cmdPlaybackSuspended     = 76
	cmdRecordSuspended       = 77
	cmdPlaybackMoved         = 78
	cmdRecordMoved           = 79
	cmdUpdateRecordProplist  = 80
	cmdUpdatePlaybackProplst = 81
	cmdUpdateClientProplist  = 82
	cmdRemoveRecordProplist  = 83
	cmdRemovePlaybackProplst = 84
	cmdRemoveClientProplist  = 85
	cmdStarted               = 86
	cmdExtension             = 87
	cmdGetCardInfo           = 88
	cmdGetCardInfoList       = 89
	cmdSetCardProfile        = 90
	cmdClientEvent           = 91
	cmdPlaybackStreamEvent   = 92
	cmdRecordStreamEvent     = 93
	cmdPlaybackBufferAttrChg = 94
	cmdRecordBufferAttrChg   = 95
	cmdSetSinkPort           = 96
	cmdSetSourcePort         = 97
	cmdSetSourceOutputVolume = 98
	cmdSetSourceOutputMute   = 99
	cmdSetPortLatencyOffset  = 100
	cmdEnableSRBChannel      = 101
	cmdDisableSRBChannel     = 102
	cmdRegisterMemfdShmid    = 103
	cmdSendObjectMessage     = 104
	cmdMax                   = 105
)

// Error codes (PA_ERR_*).
const (
	errOK             = 0
	errAccess         = 1
	errCommand        = 2
	errInvalid        = 3
	errExist          = 4
	errNoEntity       = 5
	errProtocol       = 7
	errInternal       = 10
	errBadState       = 15
	errVersion        = 17
	errTooLarge       = 18
	errNotSupported   = 19
	errNoExtension    = 21
	errNotImplemented = 23
)

const (
	protocolVersion = 35
	minVersion      = 8
	invalidIndex    = 0xFFFFFFFF
	volumeNorm      = 0x10000
	volumeMax       = 0xFFFFFFFF / 2
	cookieLength    = 256

	// Tags of a tagstruct (pulsecore/tagstruct.h).
	tagString      = 't'
	tagStringNull  = 'N'
	tagU32         = 'L'
	tagU8          = 'B'
	tagU64         = 'R'
	tagS64         = 'r'
	tagSampleSpec  = 'a'
	tagArbitrary   = 'x'
	tagBoolTrue    = '1'
	tagBoolFalse   = '0'
	tagTimeval     = 'T'
	tagUsec        = 'U'
	tagChannelMap  = 'm'
	tagCVolume     = 'v'
	tagProplist    = 'P'
	tagVolume      = 'V'
	tagFormatInfo  = 'f'
	maxTagSize     = 64 * 1024 // PA's MAX_TAG_SIZE, for one proplist value
	maxChannels    = 32
	maxChannelMap  = 32
	encodingAny    = 0
	encodingPCM    = 1
	encodingMax    = 9 // PA_ENCODING_MAX
	maxProps       = 64
	maxPropKeyLen  = 256
	maxPropValKeep = 1024
)

// Sample formats (PA_SAMPLE_*).
const (
	fmtU8 = iota
	fmtALaw
	fmtULaw
	fmtS16LE
	fmtS16BE
	fmtF32LE
	fmtF32BE
	fmtS32LE
	fmtS32BE
	fmtS24LE
	fmtS24BE
	fmtS24_32LE
	fmtS24_32BE
)

// Subscription masks and events.
const (
	subSink       = 0x0001
	subSource     = 0x0002
	subSinkInput  = 0x0004
	subClient     = 0x0020
	subServer     = 0x0080
	subMaskAll    = 0x02ff
	evSink        = 0x0000
	evSource      = 0x0001
	evSinkInput   = 0x0002
	evClient      = 0x0005
	evServer      = 0x0007
	evNew         = 0x0000
	evChange      = 0x0010
	evRemove      = 0x0020
	flagSeekMask  = 0x000000FF
	flagSHMMask   = 0xFF000000
	seekRelative  = 0
	seekAbsolute  = 1
	seekOnRead    = 2
	seekEnd       = 3
	descriptorLen = 20
)
