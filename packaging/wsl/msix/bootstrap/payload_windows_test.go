package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
)

func TestEmbeddedPackage(t *testing.T) {
	oldSize, oldHash := payloadSize, payloadSHA256
	defer func() { payloadSize, payloadSHA256 = oldSize, oldHash }()
	payloadSize = "4"
	payloadSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("msix")))
	for _, data := range []string{"stubmsix", "stubmsiy", "stubmsi", "msix", "stubmsixextra"} {
		var dst bytes.Buffer
		err := extract(bytes.NewReader([]byte(data)), int64(len(data)), &dst)
		if data == "stubmsix" {
			if err != nil || dst.String() != "msix" {
				t.Fatalf("wrong package: %v", err)
			}
		} else if err == nil {
			t.Errorf("accepted %q", data)
		}
	}
}

func TestSetupSequence(t *testing.T) {
	failure := errors.New("failed")
	for _, tc := range []struct {
		name                 string
		confirm, success     bool
		deployErr, launchErr error
		want                 string
	}{
		{"declined", false, false, nil, nil, ""},
		{"UAC canceled", true, false, nil, nil, "install"},
		{"deployment failed", true, false, failure, nil, "install"},
		{"activation failed", true, true, nil, failure, "install launch"},
		{"success", true, true, nil, nil, "install launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := ""
			err := installThenLaunch(func() bool { return tc.confirm }, func() (bool, error) { calls += "install"; return tc.success, tc.deployErr }, func() error { calls += " launch"; return tc.launchErr })
			if calls != tc.want || (err != nil) != (tc.deployErr != nil || tc.launchErr != nil) {
				t.Fatalf("calls %q, err %v", calls, err)
			}
		})
	}
}
