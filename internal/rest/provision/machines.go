package provision

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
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

// getSSHKey gives out the private key, and only here: no other answer, event or list carries it. It is not to be cached.
func (h *Handler) getSSHKey(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	k, err := h.d.Engine.GetSSHKey(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	response.Sync(w, k)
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
	if !h.checkSuggestedPlugins(w, req.SuggestedPlugins) {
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

func (h *Handler) listBoxCatalog(w http.ResponseWriter, r *http.Request, _ params) {
	check := false
	if v := r.URL.Query().Get("check_base"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			response.Invalid(w, api.FieldErrors{{Pointer: "/check_base", Reason: "must be true or false"}})
			return
		}
		check = b
	}
	c, err := h.d.Engine.ListCatalog(r.Context(), check)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if c == nil {
		c = []api.CatalogEntry{}
	}
	response.Sync(w, c)
}

func (h *Handler) listBoxCatalogProblems(w http.ResponseWriter, r *http.Request, _ params) {
	response.Sync(w, h.d.Engine.CatalogProblems())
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
	if !h.checkSuggestedPlugins(w, req.SuggestedPlugins) {
		return
	}
	op, err := h.d.Engine.AddBox(r.Context(), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

// setBoxSuggestedPlugins changes what a box suggests. It turns nothing on and changes no environment, so it is no person-only call; it is
// checked as the add of a box is.
func (h *Handler) setBoxSuggestedPlugins(w http.ResponseWriter, r *http.Request, p params) {
	if !api.ValidBoxID(p["id"]) {
		response.InvalidField(w, "/id", "not a valid box id")
		return
	}
	var req api.BoxSuggestedPlugins
	if !h.body(w, r, &req) {
		return
	}
	if !h.checkSuggestedPlugins(w, req.SuggestedPlugins) {
		return
	}
	b, err := h.d.Engine.SetBoxSuggestedPlugins(r.Context(), p["id"], req.SuggestedPlugins)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, b)
}

// checkSuggestedPlugins answers, and says false, when a suggestion names a plugin that does not ship with this daemon: only built-in plugins can
// be offered in the launch dialog, and a name that is not one is a mistake to correct now (a box that was told of one by an older daemon shows it
// as unavailable). An empty list needs no plugin service.
func (h *Handler) checkSuggestedPlugins(w http.ResponseWriter, names []string) bool {
	if len(names) == 0 {
		return true
	}
	s, ok := h.plugins(w)
	if !ok {
		return false
	}
	have := map[string]bool{}
	var list []string
	for _, p := range s.Shipped() {
		have[p.Name] = true
		list = append(list, p.Name)
	}
	var errs api.FieldErrors
	for i, n := range names {
		if !have[n] {
			errs = append(errs, api.FieldError{Pointer: "/suggested_plugins/" + strconv.Itoa(i), Reason: fmt.Sprintf("%s is not a plugin that ships with this daemon (only built-in plugins can be suggested; it has: %s)", n, strings.Join(list, ", "))})
		}
	}
	if len(errs) > 0 {
		response.Invalid(w, errs)
		return false
	}
	return true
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
	req, errs := api.DecodeBoxLaunch(data, h.specOptions(p["id"]))
	if len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	// The destinations typed in the launch form are the launching person's own rules, as if they had made them one by one: so
	// the same rule holds for them as for any rule of a person (not decided over plain http).
	if req.Egress != nil && len(req.Egress.Allow) > 0 && h.d.Egress != nil {
		if _, ok := h.egressPerson(w, r); !ok {
			return
		}
	}
	ctx := r.Context()
	var enabled []api.LaunchPlugin // the plugins this launch turned on, which a launch that then fails turns off again
	if len(req.Plugins) > 0 {
		s, ok := h.launchPlugins(w, r, req)
		if !ok {
			return
		}
		ctx = engine.WithLaunchHook(ctx, func(ctx context.Context, env string) error {
			var err error
			enabled, err = h.enableLaunchPlugins(ctx, s, env, req.Plugins)
			return err
		})
	}
	op, err := h.d.Engine.LaunchBox(ctx, p["id"], *req)
	if err != nil {
		var le *launchPluginError
		switch {
		case errors.As(err, &le):
			h.launchPluginFail(w, r, le.index, le.err)
		default:
			// A launch that failed after its plugins were turned on leaves no environment: they go with it, and so does their data.
			h.disableLaunchPlugins(ctx, string(req.Name), enabled)
			h.fail(w, r, err)
		}
		return
	}
	if req.Egress != nil {
		h.egressOfLaunch(string(req.Name), req.Name, req.Egress)
	}
	if req.ForwardAgent {
		h.syncSSHAgentSpec(string(req.Name), api.EnvironmentSpec{Machines: []api.MachineSpec{{Name: req.Name, SSH: api.SSHSpec{ForwardAgent: true, Agent: req.SSHAgent}}}})
	}
	response.Accepted(w, op)
}
