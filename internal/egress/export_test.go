package egress

import "context"

// SyncGatewaysForTest runs the gateway step of a reconcile on its own, as a reconcile that was already running when the service closed does.
func SyncGatewaysForTest(s *Service, ctx context.Context, infos []MachineInfo) {
	s.syncGateways(ctx, infos)
}
