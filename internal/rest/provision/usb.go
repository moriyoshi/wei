package provision

import (
	"fmt"
	"net/http"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// The host's USB devices in machines (docs/usb.md). Only a person attaches: MCP tokens and guests don't reach this API (MCP is
// served beside it and has no USB tool; a test checks the tool list), and what is checked here is the origin, as for every decision a
// person takes for a machine.

// usbEngine is the engine's USB part; an engine that has none answers 501.
func (h *Handler) usbEngine(w http.ResponseWriter) (engine.USB, bool) {
	u, ok := h.d.Engine.(engine.USB)
	if !ok {
		response.Error(w, http.StatusNotImplemented, "this server can't attach USB devices", nil)
		return nil, false
	}
	return u, true
}

// usbSpecErrors judges the `usb` entries of a spec that decoded: they count only when the daemon honors a Vagrantfile's USB devices.
func (h *Handler) usbSpecErrors(spec *api.EnvironmentSpec) api.FieldErrors {
	var errs api.FieldErrors
	for i, m := range spec.Machines {
		errs = append(errs, api.USBSpecErrors(m.USB, fmt.Sprintf("/machines/%d", i), h.d.USBSpecHonored)...)
	}
	return errs
}

func (h *Handler) usbPerson(w http.ResponseWriter, r *http.Request) bool {
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "USB devices are not attached over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return false
	}
	return true
}

func (h *Handler) listHostUSB(w http.ResponseWriter, r *http.Request, _ params) {
	u, ok := h.usbEngine(w)
	if !ok {
		return
	}
	l, err := u.USBHostDevices(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, l)
}

// usbMachine checks the names and that the machine is in the environment (404 otherwise).
func (h *Handler) usbMachine(w http.ResponseWriter, r *http.Request, p params) (engine.USB, bool) {
	if !h.names(w, p, "env", "machine") {
		return nil, false
	}
	u, ok := h.usbEngine(w)
	if !ok {
		return nil, false
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return u, true
}

func (h *Handler) listMachineUSB(w http.ResponseWriter, r *http.Request, p params) {
	u, ok := h.usbMachine(w, r, p)
	if !ok {
		return
	}
	l, err := u.USBAttachments(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, l)
}

func (h *Handler) attachMachineUSB(w http.ResponseWriter, r *http.Request, p params) {
	u, ok := h.usbMachine(w, r, p)
	if !ok || !h.usbPerson(w, r) {
		return
	}
	var req api.USBAttachRequest
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	a, err := u.USBAttach(r.Context(), p["env"], p["machine"], req, h.egressBy())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Created(w, a)
}

func (h *Handler) detachMachineUSB(w http.ResponseWriter, r *http.Request, p params) {
	u, ok := h.usbMachine(w, r, p)
	if !ok || !h.usbPerson(w, r) {
		return
	}
	if _, err := u.USBDetach(r.Context(), p["env"], p["machine"], p["device"], h.egressBy()); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Empty(w)
}
