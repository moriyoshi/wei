package provision

import (
	"errors"
	"net/http"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/usbsession"
)

// A person's USB device, in their browser, redirected into a virtual machine (docs/usb.md; internal/usbsession). Only a person makes one:
// a web session or the Unix socket. MCP is served beside this API and has no tool for it (a test checks the list), and a guest has no
// route here. A redirection is a session of its own, apart from the screen's.

// maxUSBMessage bounds one WebSocket message from the browser: a usbredir packet's most (a megabyte of data) and its header.
const maxUSBMessage = 1<<20 + 4096

// usbRedirectMachine checks the names, that the machine is in the environment, and that a redirection is possible at all: the daemon has
// the feature on, the person is not on plain http from another computer.
func (h *Handler) usbRedirectMachine(w http.ResponseWriter, r *http.Request, p params) (api.Machine, bool) {
	if !h.names(w, p, "env", "machine") {
		return api.Machine{}, false
	}
	if h.d.USBRedirects == nil {
		response.Error(w, http.StatusNotImplemented, "this server can't redirect USB devices", nil)
		return api.Machine{}, false
	}
	if h.d.USBOff {
		response.Error(w, http.StatusConflict, "USB is turned off in the daemon's configuration (usb.enabled)", &api.ErrorMetadata{Code: api.CodeUSBOff})
		return api.Machine{}, false
	}
	m, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return api.Machine{}, false
	}
	return m, true
}

// usbRedirectWhy says why a machine takes no redirection, in words for a person, or "".
func usbRedirectWhy(m api.Machine) string {
	switch {
	case m.Type != api.MachineVM:
		return "the machine is a container: only a virtual machine takes a device from the browser (the host's devices can be attached to a container)"
	case m.State != api.StateRunning:
		return "the machine is not running"
	}
	return ""
}

func (h *Handler) listUSBRedirects(w http.ResponseWriter, r *http.Request, p params) {
	m, ok := h.usbRedirectMachine(w, r, p)
	if !ok {
		return
	}
	list := h.mineUSB(r, p)
	out := api.USBRedirectList{Sessions: list, Slots: h.d.USBRedirects.Slots(), Used: h.d.USBRedirects.Used(p["env"], p["machine"])}
	out.Reason = usbRedirectWhy(m)
	if out.Reason == "" && out.Used >= out.Slots {
		out.Reason = "the machine has all its USB slots in use"
	}
	out.Available = out.Reason == ""
	response.Sync(w, out)
}

// mineUSB is the machine's redirections that the caller may see: on the web UI listener, its own.
func (h *Handler) mineUSB(r *http.Request, p params) []api.USBRedirect {
	var out []api.USBRedirect
	for _, v := range h.d.USBRedirects.List(p["env"], p["machine"]) {
		if h.d.Kind == Web {
			if s, ok := h.d.USBRedirects.Get(v.ID, p["env"], p["machine"]); !ok || s.Owner() != h.ownerOf(r) {
				continue
			}
		}
		out = append(out, v)
	}
	if out == nil {
		out = []api.USBRedirect{}
	}
	return out
}

func (h *Handler) createUSBRedirect(w http.ResponseWriter, r *http.Request, p params) {
	if !h.usbPerson(w, r) {
		return
	}
	m, ok := h.usbRedirectMachine(w, r, p)
	if !ok {
		return
	}
	var req api.USBRedirectRequest
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	by := h.egressBy()
	if why := usbRedirectWhy(m); why != "" {
		h.d.USBRedirects.Refused(by, p["env"], p["machine"], req, why)
		if m.Type != api.MachineVM {
			response.Invalid(w, api.FieldErrors{{Pointer: "/machine", Reason: why}})
			return
		}
		h.fail(w, r, engine.Conflict("The machine can't take a USB device now: %s.", why))
		return
	}
	c, err := h.d.USBRedirects.Create(by, h.ownerOf(r), p["env"], p["machine"], req)
	if err != nil {
		if errors.Is(err, usbsession.ErrEnded) {
			response.Error(w, http.StatusServiceUnavailable, "the daemon is shutting down", nil)
			return
		}
		h.fail(w, r, err)
		return
	}
	// A logout that came in meanwhile has run CloseOwner, which did not see the redirection (as for a screen).
	if !h.loginAlive(r) {
		h.d.USBRedirects.Delete(c.ID, p["env"], p["machine"], h.ownerOf(r))
		w.Header().Set("WWW-Authenticate", `Bearer realm="wei"`)
		response.Error(w, http.StatusUnauthorized, "the session ended while the redirection was made", nil)
		return
	}
	response.Created(w, c)
}

func (h *Handler) deleteUSBRedirect(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if h.d.USBRedirects == nil || !screenIDRe.MatchString(p["id"]) || !h.d.USBRedirects.Delete(p["id"], p["env"], p["machine"], h.ownerOf(r)) {
		response.NotFound(w, "no such USB redirection")
		return
	}
	response.Empty(w)
}

// openUSBRedirectChannel upgrades to the WebSocket that carries the usbredir protocol of one redirection.
func (h *Handler) openUSBRedirectChannel(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var sess *usbsession.Session
	if h.d.USBRedirects != nil && screenIDRe.MatchString(p["id"]) {
		sess, _ = h.d.USBRedirects.Get(p["id"], p["env"], p["machine"])
	}
	if sess == nil {
		response.NotFound(w, "no such USB redirection")
		return
	}
	if h.d.Kind == Web {
		// As for a screen: the ticket is the credential, read once, compared in constant time and never logged.
		q := r.URL.Query()
		ticket := q.Get("ticket")
		q.Del("ticket")
		r.URL.RawQuery = q.Encode()
		if r.Header.Get("Origin") == "" {
			response.Forbidden(w, "the USB channel requires an Origin header")
			return
		}
		if ticket == "" || !sess.CheckTicket(ticket) {
			response.Error(w, http.StatusUnauthorized, "missing or wrong ticket", nil)
			return
		}
	}
	// The machine's own channels are linked before the upgrade, so that what can fail is an HTTP error.
	link, err := sess.Attach(r.Context())
	if err != nil {
		if errors.Is(err, usbsession.ErrEnded) {
			response.NotFound(w, "no such USB redirection")
			return
		}
		h.fail(w, r, err)
		return
	}
	conn, err := websocket.Accept(w, r, wsOptions(r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled}))
	if err != nil {
		sess.Delete()
		return // Accept has written the error
	}
	conn.SetReadLimit(maxUSBMessage)
	link.Run(r.Context(), wsConn{conn})
}

var _ screensession.Conn = wsConn{}
