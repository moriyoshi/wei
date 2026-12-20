//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io"
)

func dial(string) (io.ReadWriteCloser, error) {
	return nil, errors.New("this program opens Windows named pipes and runs only on Windows (WSL's interop starts it)")
}

func explain(pipe string, err error) string { return fmt.Sprintf("wei-pipe-relay: %s: %v", pipe, err) }

func isClosed(err error) bool { return errors.Is(err, io.ErrClosedPipe) }
