//go:build windows

package guest

import "errors"

// certsSupported: the relay's socket is made by Unix guests only, so a Windows guest has no way to the plugin.
const certsSupported = false

func lockCerts(string) (func(), error) {
	return nil, errors.New("certificates are not supported in Windows machines")
}
