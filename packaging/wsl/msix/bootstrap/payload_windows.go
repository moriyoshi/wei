// The development installer carries a single MSIX at the end of its executable.
// The elevated process accepts no path, command, identity or options from the caller.
package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strconv"
)

var payloadSize, payloadSHA256 string // fixed at link time by bundle.py

func extract(src io.ReaderAt, length int64, dest io.Writer) error {
	n, err := strconv.ParseInt(payloadSize, 10, 64)
	if err != nil || n <= 0 || n >= length {
		return errors.New("missing or truncated wei installation package")
	}
	h := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(dest, h), io.NewSectionReader(src, length-n, n), n); err != nil {
		return err
	}
	if fmt.Sprintf("%x", h.Sum(nil)) != payloadSHA256 {
		return errors.New("damaged package, download wei setup again")
	}
	return nil
}

func installThenLaunch(confirm func() bool, install func() (bool, error), launch func() error) error {
	if !confirm() {
		return nil
	}
	ok, err := install()
	if err != nil || !ok {
		return err
	}
	return launch()
}
