package main

import (
	"bytes"
	"context"
	"errors"
	"regexp"

	"golang.org/x/crypto/bcrypt"
)

var linuxName = regexp.MustCompile("^[a-z_][a-z0-9_-]{0,31}$")

func validateAccount(name string, password, confirm []byte) error {
	if name == "root" || !linuxName.MatchString(name) {
		return errors.New("Choose a username other than root. Use 1–32 lowercase letters, digits, underscores or hyphens, starting with a letter or underscore.")
	}
	if len(password) == 0 || len(password) > 72 || bytes.IndexByte(password, 0) >= 0 {
		return errors.New("Enter a password of 1–72 UTF-8 bytes without a null character.")
	}
	if !bytes.Equal(password, confirm) {
		return errors.New("The passwords do not match. Enter both again.")
	}
	return nil
}

type installer func(context.Context, string, []byte) error

// Only the salted crypt(3) hash may leave this worker.
func installAccount(ctx context.Context, install installer, name string, password []byte) error {
	hash, err := bcrypt.GenerateFromPassword(password, 12)
	clear(password)
	if err != nil {
		return errors.New("Could not prepare the Linux password.")
	}
	defer clear(hash)
	if err := ctx.Err(); err != nil {
		return err
	}
	return install(ctx, name, hash)
}
