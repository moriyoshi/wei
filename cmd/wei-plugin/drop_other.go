//go:build !linux

package main

// dropPrivileges: only Linux has the images that need it.
func dropPrivileges(string) error { return nil }
