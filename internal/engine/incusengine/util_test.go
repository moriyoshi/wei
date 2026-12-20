package incusengine

import (
	"encoding/json"
	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/moriyoshi/wei/internal/machine"
	"net/netip"

	"github.com/moriyoshi/wei/internal/incus"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

type (
	incusExecSpec = incus.ExecSpec
	incusExecIO   = incus.ExecIO
	iapiExec      = incus.ExecSpec
)

func netipPrefix(s string) netip.Prefix { return netip.MustParsePrefix(s) }

// seedOurs is a running instance that looks like our machine, created
// "behind the daemon's back".
func seedOurs(env, name string) iapi.Instance {
	return iapi.Instance{
		Name: machine.InstanceName(env, name), Type: "container", StatusCode: iapi.Running, Status: "Running",
		Config: map[string]string{machine.KeyManaged: "true", machine.KeyEnv: env, machine.KeyMachine: name, machine.KeyType: "container"},
	}
}
