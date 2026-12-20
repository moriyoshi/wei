//go:build !windows

package guest

import (
	"context"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// putSignIn: automatic console sign-in exists for Windows machines only.
func (s *Server) putSignIn(context.Context, api.SignInRequest) (*api.SignInStatus, error) {
	return nil, unsupportedSignIn("automatic sign-in is for Windows machines")
}
