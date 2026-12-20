package screentest

import (
	"errors"
	"os"
	"path/filepath"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/clipboard"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

// Clipboard answers a clipboard request as the agent does (package
// clipboard), on the display's compositor.
func (d *Display) Clipboard(req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	rep, err := clipboard.Do(d.comp, req)
	if err != nil {
		return nil, err
	}
	return &rep, nil
}

// PersonOffers makes text the clipboard as a person's viewer does with its
// clipboard sharing: it is fetched from the viewer when somebody reads it.
func (d *Display) PersonOffers(text string) {
	d.comp.ClipboardOffer(d, func() ([]byte, error) { return []byte(text), nil })
}

// PersonLeaves is the viewer that offered going away: what it offered goes with it.
func (d *Display) PersonLeaves() { d.comp.ClipboardRelease(d) }

// GuestCopies makes a program of the guest the owner of the clipboard (or of
// the primary selection), offering mimes and serving the data as serve does.
// A window must be open, for the program to have the keyboard.
func (d *Display) GuestCopies(primary bool, mimes []string, serve wltest.ClipServe) (*wltest.ClipSource, error) {
	wh, err := d.windowHost()
	if err != nil {
		return nil, err
	}
	return wh.cli.OwnSelection(primary, mimes, serve)
}

// windowHost returns the program of the display that owns its windows,
// starting it if need be.
func (d *Display) windowHost() (*windowHost, error) {
	v, _ := hosts.LoadOrStore(d, &windowHost{})
	wh := v.(*windowHost)
	wh.once.Do(func() {
		wh.dir, wh.err = os.MkdirTemp("", "screentest-")
		if wh.err != nil {
			return
		}
		sock := filepath.Join(wh.dir, "wayland-0")
		if wh.err = d.comp.Listen(sock); wh.err != nil {
			return
		}
		wh.cli, wh.err = wltest.Dial(sock)
	})
	if wh.err != nil {
		return nil, wh.err
	}
	if wh.cli == nil {
		return nil, errors.New("no program of the display")
	}
	return wh, nil
}
