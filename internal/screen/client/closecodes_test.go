package client

import (
	"testing"

	"github.com/moriyoshi/wei/api"
)

// The client does not import the api package (see errors.go); this keeps its copies of the daemon's close codes equal to it.
func TestCloseCodesMatchTheAPI(t *testing.T) {
	for _, c := range []struct {
		name      string
		mine, api int
		code      string
	}{
		{"taken over", closeTakenOver, api.ScreenCloseTakenOver, CodeTakenOver},
		{"client finished", closeClientFinished, api.ScreenCloseClientFinished, CodeClientFinished},
		{"person took over", closePersonTookOver, api.ScreenClosePersonTookOver, CodePersonTookOver},
	} {
		if c.mine != c.api {
			t.Errorf("%s: client has %d, api has %d", c.name, c.mine, c.api)
		}
		if code, msg := Classify(&CloseError{Code: c.mine, Reason: "words"}); code != c.code || msg != "words" {
			t.Errorf("%s: Classify gave %q %q", c.name, code, msg)
		}
	}
}
