//go:build !windows

package guest

import "github.com/moriyoshi/wei/internal/agent/api"

func readLicense() *api.License { return nil }
