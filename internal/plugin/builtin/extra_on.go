//go:build egress_test

package builtin

import (
	"context"
	"net"

	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
	"github.com/moriyoshi/wei/internal/plugin/testsink"
)

// The end-to-end tests' daemons have the probe, the plugin that the scenarios of the plugin mechanism use (it answers what a test asks and
// means nothing), and the same plugin with a box image. scripts/check-release.sh looks for them in a daemon that is shipped.
func init() {
	// The fake engine runs a third-party package's plugin in the daemon's process: a package whose command is the probe's runs the probe's code.
	plugin.PackageServe = func(m plugin.Manifest) func(context.Context, net.Listener, plugin.ServeEnv) error {
		if len(m.Command) > 0 && m.Command[0] == ProbePackageCommand {
			return probe.Serve
		}
		return nil
	}
}

// ProbePackageCommand is the command of a test package that runs the probe: in a container the harness puts the daemon's program there.
const ProbePackageCommand = "/opt/probe/probe"

func extraNames() []string { return []string{probe.Name, probe.BoxName, testsink.Name} }

func extraPlugin(name string, image func() ([]byte, string, error)) *plugin.Plugin {
	switch name {
	case probe.Name:
		return probe.Plugin(image)
	case probe.BoxName:
		return probe.BoxPlugin(nil, nil) // the registry gives it the program and the recipe (builtin.go)
	case testsink.Name:
		return testsink.Plugin(image) // the OpenTelemetry sink of the tests of the observability router
	}
	return nil
}
