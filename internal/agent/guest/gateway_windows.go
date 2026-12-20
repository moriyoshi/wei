//go:build windows

package guest

import "errors"

// DefaultGateway is the address of the default route's gateway ("a.b.c.d").
func DefaultGateway() (string, error) {
	if r := defaultRoute(); r.Gateway != "" {
		return r.Gateway, nil
	}
	return "", errors.New("no default route")
}
