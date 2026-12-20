// Package logsplugin is the plugin that keeps an environment's logs, traces and metrics: the IMBH store inside a plugin's container, the one
// observability plugin that ships with the daemon (.agents/docs/design/observability-plugins.md, "O2 plan" and "O2 as built").
//
// It is three things on one port, all for the daemon alone:
//
//   - a sink of OpenTelemetry (`POST /v1/logs|traces|metrics`, the contract of O1): the daemon delivers what an application sent without reading it, with the
//     machine in headers; this plugin is the parser (package otlpintake: the caps, the time skew, the series, the `wei.*` the guest wrote dropped and the
//     identity stamped from the headers) and keeps what passes;
//   - a store (`POST /v1/store`): one request of the store protocol (package remote) for each call, for the Logs and Telemetry tabs, the command line, the
//     AI tools and the journal's records, which the daemon still makes from the guest agent's frames and which this plugin checks again (logintake.Recheck);
//   - `POST /v1/forget`: delete a machine's records (a destroyed machine, `observe logs --delete`).
//
// The program in the container is `wei-logd` (module logd, glibc, IMBH linked in) and serves this handler over IMBH; the fake engine runs Serve in the
// daemon's process over the memory store.
package logsplugin

import (
	"strconv"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore/logsrv"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// Name, Port and DataPath are the plugin's name, where its HTTP API listens in its container, and where its volume is (package logsrv has them, for the program).
const (
	Name     = logsrv.Name
	Port     = logsrv.Port
	DataPath = logsrv.DataPath
	// Entry is the catalogue entry that is the plugin's image.
	Entry = "logs-image"
	// MemoryMiB and CPUs are the container's memory and processors by default: 256 MiB and 1 (the owner's figures, 2027-01-01, confirmed by the measurements of
	// .agents/docs/design/observability-plugins.md, "Resources"). There is one store for each environment, and the program sizes its buffers from the
	// container's limit (logsrv.BufferMiB), so the two cannot disagree. The setting memory-mib raises the memory of a busy environment.
	MemoryMiB = 256
	CPUs      = 1
)

// Manifest is the plugin's manifest.
func Manifest() plugin.Manifest {
	daemon := []string{api.PluginCallerDaemon}
	sock := plugin.Listener{Kind: plugin.ListenSocket}
	sink := func(name, path string) plugin.Endpoint {
		return plugin.Endpoint{Name: name, Kind: api.PluginEndpointHTTP, Callers: daemon, Methods: []string{"POST"}, Path: path, Listener: sock,
			MaxRequest: logsrv.MaxBody, MaxResponse: 4096, Rate: 60000, Concurrent: 8}
	}
	one, many := int64(1), int64(8760)
	sixteen, big := int64(16), int64(1<<20)
	memMin, memMax := int64(logsrv.MinMemoryMiB), int64(plugin.MaxMemoryMiB)
	return plugin.Manifest{
		Name:        Name,
		Title:       "Logs and telemetry (IMBH)",
		Description: "Keeps the logs, traces and metrics of the environment's machines in IMBH, an embedded database, on a volume of the environment, and answers the Logs and Telemetry tabs, the command line and the AI tools. The daemon passes the machines' OpenTelemetry to it unread, and it checks every byte itself.",
		Command:     []string{imagecheck.ProgramPath(Name)},
		Image:       plugin.Image{Kind: api.PluginImageBox, Entry: Entry},
		Port:        Port,
		Volumes:     []plugin.Volume{{Name: "data", Path: DataPath, QuotaBytes: 4 << 30}},
		Endpoints: []plugin.Endpoint{
			sink("ingest-logs", plugin.SinkPathLogs),
			sink("ingest-traces", plugin.SinkPathTraces),
			sink("ingest-metrics", plugin.SinkPathMetrics),
			{Name: "store", Kind: api.PluginEndpointHTTP, Callers: daemon, Methods: []string{"POST"}, Path: plugin.QueryPathStore, Listener: sock,
				MaxRequest: logsrv.MaxStoreBody, MaxResponse: logsrv.MaxStoreBody, Rate: 6000, Concurrent: 32},
			{Name: "forget", Kind: api.PluginEndpointHTTP, Callers: daemon, Methods: []string{"POST"}, Path: plugin.QueryPathForget, Listener: sock,
				MaxRequest: 4 << 10, MaxResponse: 4 << 10, Rate: 600, Concurrent: 2},
			{Name: "health", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerDaemon, api.PluginCallerPerson}, Methods: []string{"GET"}, Path: "/v1/health", Listener: sock,
				MaxResponse: api.MaxHealthBodyBytes},
		},
		OTLPSink:          &plugin.OTLPSink{Logs: "ingest-logs", Traces: "ingest-traces", Metrics: "ingest-metrics"},
		OTLPQuery:         &plugin.OTLPQuery{Store: "store", Forget: "forget"},
		ReadsWhileStopped: true,
		MemoryMiB:         MemoryMiB,
		MemorySetting:     api.LogsSettingMemoryMiB,
		CPUs:              CPUs,
		Health:            "health",
		Settings:          []string{api.LogsSettingRetentionHours, api.LogsSettingMaxMiB, api.LogsSettingMemoryMiB},
		SettingDefs: []api.PluginSetting{
			{Name: api.LogsSettingRetentionHours, Title: "Retention (hours)", Description: "How long a record is kept, from when it arrived. 168 is seven days.", Type: api.PluginSettingInt,
				Default: strconv.Itoa(logsrv.DefaultRetentionHours), Min: &one, Max: &many},
			{Name: api.LogsSettingMaxMiB, Title: "Size (MiB)", Description: "How much the store of this environment may hold in all, each machine having a share. The oldest records go first.", Type: api.PluginSettingInt,
				Default: strconv.Itoa(logsrv.DefaultMaxMiB), Min: &sixteen, Max: &big},
			{Name: api.LogsSettingMemoryMiB, Title: "Memory (MiB)", Description: "The memory of the store's container; its buffers are sized from it. The default suits a few machines; raise it for an environment that logs a great deal. A change restarts the store.",
				Type: api.PluginSettingInt, Default: strconv.Itoa(MemoryMiB), Min: &memMin, Max: &memMax},
		},
		Permissions: []string{"otlp-sink:logs+traces+metrics", "volume:data"},
	}
}

// Plugin returns it as the daemon registers it: program and recipe are the box image's (builtin gives them); Serve is how the fake engine runs it in the daemon's
// process.
func Plugin(program func() ([]byte, string, error), recipe func(plugin, entry string) (string, error)) *plugin.Plugin {
	return &plugin.Plugin{Manifest: Manifest(), Program: program, Recipe: recipe, Serve: Serve}
}
