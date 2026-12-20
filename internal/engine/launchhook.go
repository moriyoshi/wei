package engine

import "context"

// LaunchHook is called by Engine.LaunchBox after the new environment is stored and before its `up` starts, with the environment's name. The
// REST layer turns a launch's plugins on there, so that the guest agent has their sockets from the first boot. An error undoes the launch: the
// environment this launch stored is forgotten, no operation starts, and LaunchBox returns the error.
type LaunchHook func(ctx context.Context, env string) error

type launchHookKey struct{}

// WithLaunchHook returns a context that LaunchBox calls hook for. (A context carries it, not a parameter, so that the engines and every wrapper of
// them keep the one signature a launch always had.)
func WithLaunchHook(ctx context.Context, hook LaunchHook) context.Context {
	return context.WithValue(ctx, launchHookKey{}, hook)
}

// LaunchHookOf is the hook ctx carries, or nil.
func LaunchHookOf(ctx context.Context) LaunchHook {
	h, _ := ctx.Value(launchHookKey{}).(LaunchHook)
	return h
}
