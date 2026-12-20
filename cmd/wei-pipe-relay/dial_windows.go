//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// dialTimeout bounds the wait for a pipe whose every instance is busy (an agent serving other clients); a missing pipe fails at once.
const dialTimeout = 3 * time.Second

func dial(pipe string) (io.ReadWriteCloser, error) {
	d := dialTimeout
	return winio.DialPipe(pipe, &d)
}

func isClosed(err error) bool {
	return errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) ||
		errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, winio.ErrFileClosed)
}

// explain turns what Windows said into what a person can do about it. The daemon shows the first 200 characters of it, so the first
// sentence says what to do.
func explain(pipe string, err error) string {
	switch {
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND):
		return `the Windows ssh-agent is not running: in Windows, start the "OpenSSH Authentication Agent" service (in Services; set it to Manual first if it is disabled), then add keys with ssh-add.`
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return fmt.Sprintf("the Windows ssh-agent is not available: access to %s was denied (the agent belongs to another Windows account).", pipe)
	case errors.Is(err, winio.ErrTimeout) || errors.Is(err, windows.ERROR_PIPE_BUSY):
		return fmt.Sprintf("the Windows ssh-agent is not available: %s is busy; no connection was free after %v.", pipe, dialTimeout)
	}
	return fmt.Sprintf("the Windows ssh-agent is not available: %s: %v", pipe, err)
}
