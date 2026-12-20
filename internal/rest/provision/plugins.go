package provision

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Plugins is the plugin service as the handlers need it (internal/plugin.Service implements it).
type Plugins interface {
	List(ctx context.Context, env string) []api.Plugin
	View(ctx context.Context, env, name string) (api.Plugin, error)
	Set(ctx context.Context, env, name string, req api.PluginSetRequest, by string) (api.Plugin, error)
	Call(ctx context.Context, env, name string, c plugin.Caller, in api.PluginCallRequest) (api.PluginCallResult, error)
	// Probe asks a running plugin for its health now; Decline answers a Vagrantfile's proposal "no"; Known says whether the daemon ships a plugin.
	Probe(ctx context.Context, env, name string) (api.Plugin, error)
	Decline(ctx context.Context, env, name, by string) (api.Plugin, error)
	Known(name string) bool
	Overview() api.PluginsOverview
	Subscribe() (<-chan struct{}, func())
	RemoveEnvironment(ctx context.Context, env string)

	// The third-party packages: stage one (created says 201), list, get, uninstall, and the policy in force.
	StagePackage(ctx context.Context, r io.Reader, sha, as, by string) (api.PluginPackage, bool, error)
	ListPackages(ctx context.Context) []api.PluginPackage
	GetPackage(ctx context.Context, digest string) (api.PluginPackage, error)
	Uninstall(ctx context.Context, digest string, deleteData bool, by string) error
	Policy(ctx context.Context) api.PluginPolicy
	// FetchPackage has the daemon download a package from an address its configuration lists and stage it (T3); the trust list is the publishers' keys
	// a person trusts.
	FetchPackage(ctx context.Context, req api.PluginFetchRequest, by string) (api.PluginPackage, bool, error)
	TrustList() []api.PluginTrustKey
	TrustAdd(ctx context.Context, req api.PluginTrustRequest, by string) (api.PluginTrustKey, error)
	TrustRemove(ctx context.Context, id, by string) error

	// Updates, rollbacks and settings of a package plugin, and the check of an entry of the Vagrantfile's plugins (a name, or a package pinned by its digest).
	Update(ctx context.Context, env, name string, req api.PluginUpdateRequest, by string) (api.Plugin, error)
	DiscardUpdate(ctx context.Context, env, name, by string) (api.Plugin, error)
	Rollback(ctx context.Context, env, name, by string) (api.Plugin, error)
	SetSettings(ctx context.Context, env, name string, req api.PluginSettingsRequest, by string) (api.Plugin, error)
	// CheckProposal says what is wrong with an entry of the Vagrantfile's plugins, naming the field under it.
	CheckProposal(ref api.PluginRef) *api.FieldError

	// CheckEnable answers a request to turn a plugin on as Set would, and changes nothing; Active says whether the plugin is on in the environment;
	// Shipped lists the built-in plugins with the manifests a person reads. A launch uses them (launch.go).
	CheckEnable(ctx context.Context, env, name string, req api.PluginSetRequest) error
	Active(env, name string) bool
	Shipped() []api.ShippedPlugin
}

func (h *Handler) plugins(w http.ResponseWriter) (Plugins, bool) {
	if h.d.Plugins == nil {
		response.Error(w, http.StatusConflict, "this daemon has no plugins", &api.ErrorMetadata{Code: api.CodePluginsUnavailable})
		return nil, false
	}
	return h.d.Plugins, true
}

// pluginsPerson is plugins for the calls that change what runs in an environment or call a plugin as a person: only a person does it.
func (h *Handler) pluginsPerson(w http.ResponseWriter, r *http.Request) (Plugins, bool) {
	s, ok := h.plugins(w)
	if !ok {
		return nil, false
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "plugins are not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return nil, false
	}
	return s, true
}

func (h *Handler) pluginFail(w http.ResponseWriter, r *http.Request, err error) {
	var ref *plugin.Refusal
	var fe *plugin.FieldError
	switch {
	case errors.Is(err, plugin.ErrUnknown):
		response.Error(w, http.StatusNotFound, "no plugin of that name ships with this daemon", &api.ErrorMetadata{Code: api.CodePluginUnknown})
	case errors.Is(err, plugin.ErrNoProposal):
		response.Error(w, http.StatusConflict, "no Vagrantfile of the environment proposes this plugin, or it is on already", &api.ErrorMetadata{Code: api.CodeAlreadyDecided})
	case errors.Is(err, plugin.ErrNotEnabled):
		response.Error(w, http.StatusConflict, "the plugin is not enabled in this environment", &api.ErrorMetadata{Code: api.CodePluginOff})
	case errors.As(err, &ref):
		meta := &api.ErrorMetadata{Code: ref.Code}
		if ref.Pointer != "" {
			meta.Fields = api.FieldErrors{{Pointer: ref.Pointer, Reason: ref.Message}}
		}
		response.Error(w, ref.Status, ref.Message, meta)
	case errors.As(err, &fe):
		response.InvalidField(w, fe.Pointer, fe.Reason)
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) listPlugins(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, s.List(r.Context(), p["env"]))
}

func (h *Handler) getPlugin(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "plugin", p["plugin"]) {
		return
	}
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := s.View(r.Context(), p["env"], p["plugin"])
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) putPlugin(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "plugin", p["plugin"]) {
		return
	}
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	var req api.PluginSetRequest
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := s.Set(r.Context(), p["env"], p["plugin"], req, "person")
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) declinePlugin(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "plugin", p["plugin"]) {
		return
	}
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := s.Decline(r.Context(), p["env"], p["plugin"], "person")
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

// probePlugin asks a running plugin for its health now. It changes nothing and reads what the plugin says of itself, so it is not held to a
// person over plain http.
func (h *Handler) probePlugin(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "plugin", p["plugin"]) {
		return
	}
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := s.Probe(r.Context(), p["env"], p["plugin"])
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

// pluginSpecErrors checks the plugins a spec lists: a name must be a plugin this daemon ships, and an object proposes a third-party package by its digest
// (the shape of each was checked already). An entry that is not right is refused naming its field, not ignored. Nothing here installs or fetches anything.
func (h *Handler) pluginSpecErrors(spec *api.EnvironmentSpec) api.FieldErrors {
	var errs api.FieldErrors
	for i, ref := range spec.Plugins {
		if h.d.Plugins == nil {
			return append(errs, api.FieldError{Pointer: "/plugins", Reason: "this daemon has no plugins, so the Vagrantfile can't list one"})
		}
		if fe := h.d.Plugins.CheckProposal(ref); fe != nil {
			errs = append(errs, api.FieldError{Pointer: fmt.Sprintf("/plugins/%d%s", i, fe.Pointer), Reason: fe.Reason})
		}
	}
	return errs
}

// updatePlugin stages a package beside the one a plugin runs (no accept), or switches to it (accept is the hash of its manifest that the person saw).
func (h *Handler) updatePlugin(w http.ResponseWriter, r *http.Request, p params) {
	h.pluginAction(w, r, p, func(u Plugins, env, name string) (api.Plugin, error) {
		var req api.PluginUpdateRequest
		if !h.body(w, r, &req) {
			return api.Plugin{}, errDone
		}
		if errs := req.Validate(); len(errs) > 0 {
			response.Invalid(w, errs)
			return api.Plugin{}, errDone
		}
		return u.Update(r.Context(), env, name, req, h.person())
	})
}

func (h *Handler) discardPluginUpdate(w http.ResponseWriter, r *http.Request, p params) {
	h.pluginAction(w, r, p, func(u Plugins, env, name string) (api.Plugin, error) {
		return u.DiscardUpdate(r.Context(), env, name, h.person())
	})
}

func (h *Handler) rollbackPlugin(w http.ResponseWriter, r *http.Request, p params) {
	h.pluginAction(w, r, p, func(u Plugins, env, name string) (api.Plugin, error) {
		return u.Rollback(r.Context(), env, name, h.person())
	})
}

func (h *Handler) setPluginSettings(w http.ResponseWriter, r *http.Request, p params) {
	h.pluginAction(w, r, p, func(u Plugins, env, name string) (api.Plugin, error) {
		var req api.PluginSettingsRequest
		if !h.body(w, r, &req) {
			return api.Plugin{}, errDone
		}
		if errs := req.Validate(); len(errs) > 0 {
			response.Invalid(w, errs)
			return api.Plugin{}, errDone
		}
		return u.SetSettings(r.Context(), env, name, req, h.person())
	})
}

// errDone says the handler has answered already.
var errDone = errors.New("answered")

// person says who the change log names for a call a person makes.
func (h *Handler) person() string { return "person" }

// pluginAction is the shape of the calls on a plugin of an environment that a person makes: the names are right, the environment is there, then do.
func (h *Handler) pluginAction(w http.ResponseWriter, r *http.Request, p params, do func(u Plugins, env, name string) (api.Plugin, error)) {
	if !name(w, "env", p["env"]) || !name(w, "plugin", p["plugin"]) {
		return
	}
	u, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := do(u, p["env"], p["plugin"])
	switch {
	case errors.Is(err, errDone):
		return
	case err != nil:
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) callPlugin(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "plugin", p["plugin"]) {
		return
	}
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	var req api.PluginCallRequest
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	via := "web"
	if h.d.Kind == Socket {
		via = "socket"
	}
	out, err := s.Call(r.Context(), p["env"], p["plugin"], plugin.Caller{Kind: api.PluginCallerPerson, Person: via}, req)
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) getPlugins(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	response.Sync(w, s.Overview())
}

func (h *Handler) uploadPluginPackage(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	sha, as := q.Get("sha256"), q.Get("as")
	if sha != "" && !validDigest(sha) {
		response.InvalidField(w, "/sha256", "is not 64 lowercase hexadecimal digits")
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/octet-stream" {
		response.Error(w, http.StatusUnsupportedMediaType, "Content-Type must be application/octet-stream", nil)
		return
	}
	v, created, err := s.StagePackage(r.Context(), r.Body, sha, as, "person")
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			response.Error(w, http.StatusRequestEntityTooLarge, "the package is too large", nil)
			return
		}
		h.pluginFail(w, r, err)
		return
	}
	if created {
		response.Created(w, v)
		return
	}
	response.Sync(w, v)
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (h *Handler) listPluginPackages(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	response.Sync(w, s.ListPackages(r.Context()))
}

func (h *Handler) getPluginPackage(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	if !validDigest(p["digest"]) {
		response.InvalidField(w, "/digest", "is not 64 lowercase hexadecimal digits")
		return
	}
	v, err := s.GetPackage(r.Context(), p["digest"])
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) deletePluginPackage(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	if !validDigest(p["digest"]) {
		response.InvalidField(w, "/digest", "is not 64 lowercase hexadecimal digits")
		return
	}
	del := false
	switch v := r.URL.Query().Get("delete_data"); v {
	case "", "false":
	case "true":
		del = true
	default:
		response.InvalidField(w, "/delete_data", "is true or false")
		return
	}
	if err := s.Uninstall(r.Context(), p["digest"], del, "person"); err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) getPluginPolicy(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	response.Sync(w, s.Policy(r.Context()))
}

// fetchPluginPackage has the daemon fetch a package from an address that plugins.third_party.url_allow lists and stage it as an upload is staged.
func (h *Handler) fetchPluginPackage(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	var req api.PluginFetchRequest
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	v, created, err := s.FetchPackage(r.Context(), req, "person")
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	if created {
		response.Created(w, v)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) listPluginTrust(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	response.Sync(w, s.TrustList())
}

func (h *Handler) addPluginTrust(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	var req api.PluginTrustRequest
	if !h.body(w, r, &req) {
		return
	}
	if errs := req.Validate(); len(errs) > 0 {
		response.Invalid(w, errs)
		return
	}
	v, err := s.TrustAdd(r.Context(), req, "person")
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Created(w, v)
}

func (h *Handler) removePluginTrust(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return
	}
	if !validDigest(p["id"]) {
		response.InvalidField(w, "/id", "is not 64 lowercase hexadecimal digits")
		return
	}
	if err := s.TrustRemove(r.Context(), p["id"], "person"); err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Empty(w)
}

// pluginSkillReader is what reads one skill of a plugin (internal/plugin.Service has it; a fake of the handlers' tests may not).
type pluginSkillReader interface {
	SkillText(plugin, skill, digest string) (api.PluginSkillText, error)
}

// getPluginSkill is the text of one skill of a plugin, which a person reads in full before accepting it.
func (h *Handler) getPluginSkill(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "plugin", p["plugin"]) || !name(w, "skill", p["skill"]) {
		return
	}
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	digest := r.URL.Query().Get("package")
	if digest != "" && !validDigest(digest) {
		response.InvalidField(w, "/package", "is not 64 lowercase hexadecimal digits")
		return
	}
	sr, ok := s.(pluginSkillReader)
	if !ok {
		response.Error(w, http.StatusNotFound, "this daemon's plugins have no skills", &api.ErrorMetadata{Code: api.CodePluginUnknown})
		return
	}
	v, err := sr.SkillText(p["plugin"], p["skill"], digest)
	if err != nil {
		h.pluginFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

// listShippedPlugins is what a person reads to decide on a plugin before the environment exists (the launch dialog).
func (h *Handler) listShippedPlugins(w http.ResponseWriter, r *http.Request, _ params) {
	s, ok := h.plugins(w)
	if !ok {
		return
	}
	response.Sync(w, s.Shipped())
}

// launchPluginError is a plugin of a launch that could not be turned on: which entry, and why.
type launchPluginError struct {
	index int
	err   error
}

func (e *launchPluginError) Error() string { return fmt.Sprintf("/plugins/%d: %v", e.index, e.err) }
func (e *launchPluginError) Unwrap() error { return e.err }

// launchPlugins checks the plugins a launch turns on before anything is made, and answers when one is wrong (then ok is false): only a person
// turns a plugin on, so an address that is not secure is refused as the enable call refuses it, and every entry is held to what that call holds it to.
func (h *Handler) launchPlugins(w http.ResponseWriter, r *http.Request, req *api.BoxLaunch) (Plugins, bool) {
	s, ok := h.pluginsPerson(w, r)
	if !ok {
		return nil, false
	}
	env := string(req.Name)
	// An environment of that name makes the launch a conflict, which the engine says; what is on in it is not the question.
	_, err := h.d.Engine.GetEnvironment(r.Context(), env)
	exists := err == nil
	for i, lp := range req.Plugins {
		if !exists && s.Active(env, lp.Name) {
			response.InvalidField(w, fmt.Sprintf("/plugins/%d/name", i), "is on already in an environment of this name: a launch makes a new one, so turn it off there first")
			return nil, false
		}
		if err := s.CheckEnable(r.Context(), env, lp.Name, lp.SetRequest()); err != nil {
			h.launchPluginFail(w, r, i, err)
			return nil, false
		}
	}
	return s, true
}

// enableLaunchPlugins turns the plugins of a launch on in the new environment, in order, as the person decided. One that fails turns the ones
// before it off again, with their data, and the error says which entry it was. It returns what it turned on.
func (h *Handler) enableLaunchPlugins(ctx context.Context, s Plugins, env string, list []api.LaunchPlugin) ([]api.LaunchPlugin, error) {
	var done []api.LaunchPlugin
	for i, lp := range list {
		if _, err := s.Set(ctx, env, lp.Name, lp.SetRequest(), h.person()); err != nil {
			h.disableLaunchPlugins(ctx, env, done)
			return nil, &launchPluginError{index: i, err: err}
		}
		done = append(done, lp)
	}
	return done, nil
}

// disableLaunchPlugins undoes enableLaunchPlugins: the environment is gone (or was never made), so the data the plugins made goes too.
func (h *Handler) disableLaunchPlugins(ctx context.Context, env string, list []api.LaunchPlugin) {
	if h.d.Plugins == nil {
		return
	}
	for _, lp := range slices.Backward(list) {
		if _, err := h.d.Plugins.Set(context.WithoutCancel(ctx), env, lp.Name, api.PluginSetRequest{Enabled: false, DeleteData: true}, h.person()); err != nil {
			h.log.Warn("couldn't turn off a plugin of a launch that failed", "environment", env, "plugin", lp.Name, "error", err)
		}
	}
}

// launchPluginFail answers for the entry i of a launch's plugins, naming the field under /plugins/i as the enable call names it in its own body
// (a plugin the daemon doesn't have is the entry's name: this is not a 404 of the route).
func (h *Handler) launchPluginFail(w http.ResponseWriter, r *http.Request, i int, err error) {
	at := fmt.Sprintf("/plugins/%d", i)
	var ref *plugin.Refusal
	var fe *plugin.FieldError
	switch {
	case errors.Is(err, plugin.ErrUnknown):
		response.InvalidField(w, at+"/name", "no plugin of that name ships with this daemon, and no package is installed under it")
	case errors.As(err, &fe):
		response.InvalidField(w, at+launchPointer(fe.Pointer), fe.Reason)
	case errors.As(err, &ref):
		meta := &api.ErrorMetadata{Code: ref.Code, Fields: api.FieldErrors{{Pointer: at + launchPointer(ref.Pointer), Reason: ref.Message}}}
		response.Error(w, ref.Status, ref.Message, meta)
	default:
		h.fail(w, r, err)
	}
}

// launchPointer is the part of a pointer into the enable call's body that a launch's entry has too; the rest (a volume, say) is the entry itself.
func launchPointer(p string) string {
	for _, f := range []string{"/accept", "/package", "/machines"} {
		if p == f || strings.HasPrefix(p, f+"/") {
			return p
		}
	}
	return ""
}
