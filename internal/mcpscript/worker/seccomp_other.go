//go:build !linux

package worker

import "errors"

func confine() (string, error) { return "", errors.New("no system call filter on this system") }
