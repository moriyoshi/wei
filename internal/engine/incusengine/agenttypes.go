package incusengine

import (
	"fmt"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/machine"
)

type (
	agentUserRequest = agentapi.UserRequest
	agentUserStatus  = agentapi.UserStatus
)

func agentNetwork(hostname string, nics []machine.NICPlan) agentapi.NetworkConfig {
	cfg := agentapi.NetworkConfig{Hostname: hostname}
	for _, n := range nics {
		ic := agentapi.InterfaceConfig{MAC: n.MAC, AutoConfig: n.AutoConfig}
		if n.IP.IsValid() {
			ic.Addresses = []string{fmt.Sprintf("%s/%d", n.IP, n.Subnet.Bits())}
		}
		cfg.Interfaces = append(cfg.Interfaces, ic)
	}
	return cfg
}
