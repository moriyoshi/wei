//go:build windows

package guest

import "context"

// keepFresh has nothing to do on Windows: the session helper is a child of the service in a job object and ends with it
// (desktopManager.watch), so after an upgrade the next helper is the new program.
func (m *desktopManager) keepFresh(ctx context.Context) {}
