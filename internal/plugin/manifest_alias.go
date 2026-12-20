package plugin

import "github.com/moriyoshi/wei/internal/plugin/manifest"

// The manifest as data, its parsing and validation, the third-party table and the package file's pack and inspect are in
// internal/plugin/manifest, a leaf that the CLI links without the engine or Incus (cmd/wei/deps_test.go). These names are what
// this package and its callers use of it.

type (
	Doc            = manifest.Doc
	Endpoint       = manifest.Endpoint
	MCPTool        = manifest.MCPTool
	Image          = manifest.Image
	Inspected      = manifest.Inspected
	Listener       = manifest.Listener
	Manifest       = manifest.Manifest
	OTLPSink       = manifest.OTLPSink
	OTLPQuery      = manifest.OTLPQuery
	ManifestError  = manifest.ManifestError
	PackOptions    = manifest.PackOptions
	Packed         = manifest.Packed
	ParseOptions   = manifest.ParseOptions
	Relay          = manifest.Relay
	Skill          = manifest.Skill
	SkillTree      = manifest.SkillTree
	ThirdParty     = manifest.ThirdParty
	Volume         = manifest.Volume
	VolumeTemplate = manifest.VolumeTemplate
)

const (
	CallbackCertsIssueService   = manifest.CallbackCertsIssueService
	CallbackEgressTrustCoverage = manifest.CallbackEgressTrustCoverage
	CallbackGossipMachineConfig = manifest.CallbackGossipMachineConfig
	CallbackMachinesList        = manifest.CallbackMachinesList
	CallbackRelay               = manifest.CallbackRelay
	CallbackSignSSHSIG          = manifest.CallbackSignSSHSIG
	DefaultMemoryMiB            = manifest.DefaultMemoryMiB
	IDMapSize                   = manifest.IDMapSize
	ListenLoopback              = manifest.ListenLoopback
	ListenSocket                = manifest.ListenSocket
	MaxCPUs                     = manifest.MaxCPUs
	MaxIdleSeconds              = manifest.MaxIdleSeconds
	MaxMaxRequest               = manifest.MaxMaxRequest
	MaxMemoryMiB                = manifest.MaxMemoryMiB
	SinkPathLogs                = manifest.SinkPathLogs
	SinkPathTraces              = manifest.SinkPathTraces
	SinkPathMetrics             = manifest.SinkPathMetrics
	QueryPathStore              = manifest.QueryPathStore
	QueryPathForget             = manifest.QueryPathForget
	PluginUID                   = manifest.PluginUID
	ProcessesForTheDaemon       = manifest.ProcessesForTheDaemon
	RootDiskMiB                 = manifest.RootDiskMiB
	SelectMountTransport        = manifest.SelectMountTransport
	ThirdPartyOff               = manifest.ThirdPartyOff
	ThirdPartyAllowlist         = manifest.ThirdPartyAllowlist
)

var (
	CheckThirdPartyName = manifest.CheckThirdPartyName
	DecodeDoc           = manifest.DecodeDoc
	Inspect             = manifest.Inspect
	Pack                = manifest.Pack
	ParseManifest       = manifest.ParseManifest
	RelaysOf            = manifest.RelaysOf
	Reserved            = manifest.Reserved
	SandboxArgv         = manifest.SandboxArgv
	SetImage            = manifest.SetImage
)

// Not exported in the API of the daemon, only used inside this package.
var (
	oneLine            = manifest.OneLine
	clipText           = manifest.ClipText
	volumeObject       = manifest.VolumeObject
	legacyVolumeObject = manifest.LegacyVolumeObject
	cleanReadme        = manifest.CleanReadme
	permVolume         = manifest.PermVolume
	permCallback       = manifest.PermCallback
	permMachines       = manifest.PermMachines
	permAgents         = manifest.PermAgents
	permFeature        = manifest.PermFeature
	permOTLPSink       = manifest.PermOTLPSink
)
