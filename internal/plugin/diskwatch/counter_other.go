//go:build !linux

package diskwatch

import (
	"errors"
	"time"
)

// Only a Linux host has the storage pools a plugin's folders are looked at in.
var ErrUnsupported = errors.New("diskwatch: the soft disk limit is kept on Linux hosts only")

func newRealCounter([]Folder, int) (counterAPI, error) { return nil, ErrUnsupported }

// StatfsUsed is how much of the file system of path is in use.
func StatfsUsed(string) (uint64, error) { return 0, ErrUnsupported }

var _ = time.Second
