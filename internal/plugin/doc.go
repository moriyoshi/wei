// Package plugin is the plugin mechanism (.agents/docs/design/plugins.md): a plugin is a service of one environment, a container the daemon
// makes from an image it ships and supervises, with a volume of the environment for its data, whose API machines and the host reach only
// through the daemon, which says who is calling.
//
// The manifest, as data, is in internal/plugin/manifest (a leaf that the CLI links without the engine); this package has its names (manifest_alias.go).
package plugin
