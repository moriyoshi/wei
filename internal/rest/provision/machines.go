package provision

import (
	"net/http"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

func (h *Handler) names(w http.ResponseWriter, p params, labels ...string) bool {
	for _, l := range labels {
		if !name(w, l, p[l]) {
			return false
		}
	}
	return true
}

func (h *Handler) getMachine(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	m, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, m)
}

func (h *Handler) getSSHConfig(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	c, err := h.d.Engine.GetSSHConfig(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if c.HostKeys == nil {
		c.HostKeys = []string{}
	}
	response.Sync(w, c)
}

func (h *Handler) uploadToMachine(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.UploadRequest
	if !h.body(w, r, &req) {
		return
	}
	if h.d.Store != nil && !h.d.Store.HasUpload(string(req.Upload)) {
		response.InvalidField(w, "/upload", "no such upload; send it with POST /uploads first")
		return
	}
	op, err := h.d.Engine.Upload(r.Context(), p["env"], p["machine"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) packageMachine(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.PackageRequest
	if !h.body(w, r, &req) {
		return
	}
	op, err := h.d.Engine.Package(r.Context(), p["env"], p["machine"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) listSnapshots(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	s, err := h.d.Engine.ListSnapshots(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if s == nil {
		s = []api.Snapshot{}
	}
	response.Sync(w, s)
}

func (h *Handler) saveSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine", "snapshot") {
		return
	}
	var req api.SnapshotSaveRequest
	if !h.body(w, r, &req) {
		return
	}
	op, err := h.d.Engine.SaveSnapshot(r.Context(), p["env"], p["machine"], p["snapshot"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) deleteSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine", "snapshot") {
		return
	}
	op, err := h.d.Engine.DeleteSnapshot(r.Context(), p["env"], p["machine"], p["snapshot"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) restoreSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine", "snapshot") {
		return
	}
	req := api.NewSnapshotRestoreRequest()
	if !h.body(w, r, &req) {
		return
	}
	op, err := h.d.Engine.RestoreSnapshot(r.Context(), p["env"], p["machine"], p["snapshot"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) listEnvironmentSnapshots(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	s, err := h.d.Engine.ListEnvironmentSnapshots(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if s == nil {
		s = []api.EnvironmentSnapshot{}
	}
	response.Sync(w, s)
}

func (h *Handler) saveEnvironmentSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "snapshot") {
		return
	}
	req := api.NewEnvSnapshotSaveRequest()
	if !h.body(w, r, &req) {
		return
	}
	op, err := h.d.Engine.SaveEnvironmentSnapshot(r.Context(), p["env"], p["snapshot"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) deleteEnvironmentSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "snapshot") {
		return
	}
	op, err := h.d.Engine.DeleteEnvironmentSnapshot(r.Context(), p["env"], p["snapshot"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) restoreEnvironmentSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "snapshot") {
		return
	}
	req := api.NewEnvSnapshotRestoreRequest()
	if !h.body(w, r, &req) {
		return
	}
	op, err := h.d.Engine.RestoreEnvironmentSnapshot(r.Context(), p["env"], p["snapshot"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) listBoxes(w http.ResponseWriter, r *http.Request, _ params) {
	b, err := h.d.Engine.ListBoxes(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if b == nil {
		b = []api.Box{}
	}
	response.Sync(w, b)
}

func (h *Handler) addBox(w http.ResponseWriter, r *http.Request, _ params) {
	req := api.BoxAdd{Type: api.MachineContainer}
	if !h.body(w, r, &req) {
		return
	}
	if req.Upload != "" && h.d.Store != nil && !h.d.Store.HasUpload(string(req.Upload)) {
		response.InvalidField(w, "/upload", "no such upload; send it with POST /uploads first")
		return
	}
	op, err := h.d.Engine.AddBox(r.Context(), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) removeBox(w http.ResponseWriter, r *http.Request, p params) {
	if !api.ValidBoxID(p["id"]) {
		response.InvalidField(w, "/id", "not a valid box id")
		return
	}
	op, err := h.d.Engine.RemoveBox(r.Context(), p["id"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

func (h *Handler) launchBox(w http.ResponseWriter, r *http.Request, p params) {
	if !api.ValidBoxID(p["id"]) {
		response.InvalidField(w, "/id", "not a valid box id")
		return
	}
	data, ok := h.readBody(w, r)
	if !ok {
		return
	}
	req, errs := api.DecodeBoxLaunch(data, api.SpecOptions{ForwardAddress: h.d.ForwardAddress, ReservedPorts: h.d.ReservedPorts})
	if len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	op, err := h.d.Engine.LaunchBox(r.Context(), p["id"], *req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}
