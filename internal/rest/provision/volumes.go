package provision

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/volumes"
)

// Volumes is the volume service as the handlers need it (internal/volumes.Service implements it).
type Volumes interface {
	List(ctx context.Context, env string) ([]api.Volume, error)
	Get(ctx context.Context, env, name string) (api.Volume, error)
	Create(ctx context.Context, env string, req api.VolumeRequest, by string) (api.Volume, error)
	Patch(ctx context.Context, env, name string, p api.VolumePatch, by string) (api.Volume, error)
	Delete(ctx context.Context, env, name, by string) error
	AddMember(ctx context.Context, env, name string, m api.VolumeMemberSpec, by string) (api.Volume, error)
	RemoveMember(ctx context.Context, env, name, machine, by string) (api.Volume, error)
	Snapshots(ctx context.Context, env, name string) ([]api.VolumeSnapshot, error)
	SaveSnapshot(ctx context.Context, env, name, snap, by string) (api.VolumeSnapshot, error)
	DeleteSnapshot(ctx context.Context, env, name, snap, by string) error
	RestoreSnapshot(ctx context.Context, env, name, snap, by string) (api.Volume, error)
	ExportCheck(ctx context.Context, env, name string) error
	Export(ctx context.Context, env, name, by string, begin func(filename string) (io.Writer, error)) error
	Import(ctx context.Context, env, name string, body io.Reader, limit int64, by string) (api.Volume, error)
	Files(ctx context.Context, env, name string) (api.VolumeFiles, error)
	SetFile(ctx context.Context, env, name, key string, body api.VolumeFileBody, by string) (api.Volume, error)
	RemoveFile(ctx context.Context, env, name, key, by string) (api.Volume, error)
	Overview(ctx context.Context) api.VolumesOverview
	Subscribe() (<-chan struct{}, func())
	MachineVolumes(ctx context.Context, env, machine string) (api.MachineVolumes, error)
	Mount(ctx context.Context, env, machine, volume, path, by string) (api.MachineVolume, error)
	Unmount(ctx context.Context, env, machine, volume, by string) (api.MachineVolume, error)
	SyncSpec(ctx context.Context, env string, specs []api.VolumeSpec) []error
	CheckSpec(env string, specs []api.VolumeSpec) api.FieldErrors
	Requests(env string) []api.VolumeAsk
	Decide(ctx context.Context, env, id string, d api.VolumeAskDecision, by string) (api.VolumeAsk, error)
	ForgetEnvironment(ctx context.Context, env string)
	KeepEnvironment(ctx context.Context, env string)
}

// volumesBy names who changed a volume: a person at a page, a person at the socket, or incusd's proxy.
func (h *Handler) volumesBy() string { return volumes.SourcePerson }

func (h *Handler) volumes(w http.ResponseWriter) (Volumes, bool) {
	if h.d.Volumes == nil {
		response.Error(w, http.StatusConflict, "this daemon has no volumes feature", &api.ErrorMetadata{Code: api.CodeVolumesUnavailable})
		return nil, false
	}
	return h.d.Volumes, true
}

// volumesPerson is volumes for the calls that change what machines have: only a person does it (MCP tokens and guests don't reach this
// API; what is checked here is the origin, as for a secret).
func (h *Handler) volumesPerson(w http.ResponseWriter, r *http.Request) (Volumes, bool) {
	v, ok := h.volumes(w)
	if !ok {
		return nil, false
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "what machines have mounted is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return nil, false
	}
	return v, true
}

func (h *Handler) volumeFail(w http.ResponseWriter, r *http.Request, err error) {
	var ref *volumes.Refusal
	if errors.As(err, &ref) {
		if ref.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(ref.RetryAfter.Seconds())+1))
		}
		response.Error(w, ref.Status, ref.Message, &api.ErrorMetadata{Code: ref.Code})
		return
	}
	h.fail(w, r, err)
}

// syncVolumesSpec hands the volumes of a spec that was accepted to the service.
func (h *Handler) syncVolumesSpec(ctx context.Context, env string, spec api.EnvironmentSpec) {
	if h.d.Volumes == nil {
		return
	}
	for _, err := range h.d.Volumes.SyncSpec(ctx, env, spec.Volumes) {
		h.d.Log.Warn("volumes: a volume of the spec was not kept", "environment", env, "error", err)
	}
}

// volumeSpecErrors says which volumes of a spec the daemon's limits refuse (the total of the shared volumes' sizes), naming each field.
func (h *Handler) volumeSpecErrors(env string, spec *api.EnvironmentSpec) api.FieldErrors {
	if h.d.Volumes == nil || spec == nil || len(spec.Volumes) == 0 {
		return nil
	}
	return h.d.Volumes.CheckSpec(env, spec.Volumes)
}

func (h *Handler) listVolumeRequests(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, v.Requests(p["env"]))
}

var volumeAskID = regexp.MustCompile(`^vr_[0-9a-f]{1,16}$`)

// decideVolumeRequest is a person's answer to a machine's request for a volume. Only a person: the origin is checked as for every change of what
// machines have, and nothing a machine sends (or an MCP token, which does not reach this API) can come here.
func (h *Handler) decideVolumeRequest(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	if !volumeAskID.MatchString(p["id"]) {
		response.NotFound(w, "no such request")
		return
	}
	var req api.VolumeAskDecision
	if !h.body(w, r, &req) {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	out, err := v.Decide(r.Context(), p["env"], p["id"], req, h.egressBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// getVolumes is the volumes event of the state stream, for a client that has not seen one yet.
func (h *Handler) getVolumes(w http.ResponseWriter, r *http.Request, _ params) {
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	response.Sync(w, v.Overview(r.Context()))
}

func (h *Handler) listVolumes(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	out, err := v.List(r.Context(), p["env"])
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) getVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	out, err := v.Get(r.Context(), p["env"], p["volume"])
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) createVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var req api.VolumeRequest
	if !h.body(w, r, &req) {
		return
	}
	out, err := v.Create(r.Context(), p["env"], req, h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) updateVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var req api.VolumePatch
	if !h.body(w, r, &req) {
		return
	}
	out, err := v.Patch(r.Context(), p["env"], p["volume"], req, h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) deleteVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	if err := v.Delete(r.Context(), p["env"], p["volume"], h.volumesBy()); err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) addVolumeMember(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var req api.VolumeMemberSpec
	if !h.body(w, r, &req) {
		return
	}
	out, err := v.AddMember(r.Context(), p["env"], p["volume"], req, h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) removeVolumeMember(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	out, err := v.RemoveMember(r.Context(), p["env"], p["volume"], p["member"], h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) getMachineVolumes(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "machine", p["machine"]) {
		return
	}
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	out, err := v.MachineVolumes(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) mountVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "machine", p["machine"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var req api.VolumeMountRequest
	if r.ContentLength != 0 && !h.body(w, r, &req) {
		return
	}
	out, err := v.Mount(r.Context(), p["env"], p["machine"], p["volume"], req.Path, h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) unmountVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "machine", p["machine"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	out, err := v.Unmount(r.Context(), p["env"], p["machine"], p["volume"], h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) getVolumeFiles(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	out, err := v.Files(r.Context(), p["env"], p["volume"])
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) setVolumeFile(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) || !volumeKey(w, p["key"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var req api.VolumeFileBody
	if !h.body(w, r, &req) {
		return
	}
	out, err := v.SetFile(r.Context(), p["env"], p["volume"], p["key"], req, h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) removeVolumeFile(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) || !volumeKey(w, p["key"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	out, err := v.RemoveFile(r.Context(), p["env"], p["volume"], p["key"], h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// volumeKey checks the file name in a path before it is used for anything. The router has unescaped the segment once (a %2F stays inside
// it and is refused here as a "/"; a literal "%" is a character of the name); the service stores the NFC form.
func volumeKey(w http.ResponseWriter, key string) bool {
	if _, why := api.CleanVolumeKey(key); why != "" {
		response.InvalidField(w, "/key", why)
		return false
	}
	return true
}

func (h *Handler) listVolumeSnapshots(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumes(w)
	if !ok {
		return
	}
	out, err := v.Snapshots(r.Context(), p["env"], p["volume"])
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) createVolumeSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var req api.VolumeSnapshotRequest
	if !h.body(w, r, &req) {
		return
	}
	out, err := v.SaveSnapshot(r.Context(), p["env"], p["volume"], string(req.Name), h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

func (h *Handler) deleteVolumeSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) || !name(w, "snapshot", p["snapshot"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	if err := v.DeleteSnapshot(r.Context(), p["env"], p["volume"], p["snapshot"], h.volumesBy()); err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) restoreVolumeSnapshot(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) || !name(w, "snapshot", p["snapshot"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	out, err := v.RestoreSnapshot(r.Context(), p["env"], p["volume"], p["snapshot"], h.volumesBy())
	if err != nil {
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// started tells whether anything was written: a download that failed before its first byte is an ordinary error answer, and one that
// failed after it can only be cut off.
type started struct {
	w io.Writer
	n int64
}

func (s *started) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	s.n += int64(n)
	return n, err
}

// exportVolume streams a volume as an archive (not an envelope). The headers are set when the service has found the volume exportable;
// an error before the first byte is the usual error answer, and one after it ends the connection, so that the client sees a download that
// did not finish and not a short file that looks whole.
func (h *Handler) exportVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	var out *started
	err := v.Export(r.Context(), p["env"], p["volume"], h.volumesBy(), func(filename string) (io.Writer, error) {
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		w.Header().Set("Cache-Control", "no-store")
		// The download is made from a link that carries a token; the page it was reached from must not learn it, nor any other.
		w.Header().Set("Referrer-Policy", "no-referrer")
		out = &started{w: w}
		return out, nil
	})
	if err != nil {
		if out != nil && out.n > 0 {
			h.log.Warn("a volume export stopped part-way", "environment", p["env"], "volume", p["volume"], "bytes", out.n, "error", err)
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("Content-Disposition")
		w.Header().Del("Cache-Control")
		w.Header().Del("Referrer-Policy")
		h.volumeFail(w, r, err)
	}
}

// createVolumeExportToken makes the token with which a browser downloads an export as an ordinary download (the web UI listener only: the
// Unix socket and the proxy need none, as the client sends its own credentials with the export request). It looks at the volume first,
// so that a volume that is gone or can't be exported is the answer here, in the page, and not a download that fails. The token is for this
// volume only, works once, and lasts a minute (see webui.ExportTokenTTL).
func (h *Handler) createVolumeExportToken(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) || !name(w, "volume", p["volume"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	if h.d.Kind != Web || h.d.Auth == nil {
		response.Forbidden(w, "export tokens exist on the web UI listener only: the Unix socket and the command line download an export directly")
		return
	}
	if err := v.ExportCheck(r.Context(), p["env"], p["volume"]); err != nil {
		h.volumeFail(w, r, err)
		return
	}
	s, err := h.d.Auth.IssueExportToken(p["env"], p["volume"], OriginFrom(r.Context()))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Secret(w, s)
}

// archiveTypes are the Content-Types of an import.
var archiveTypes = map[string]bool{
	"application/gzip": true, "application/x-gzip": true, "application/x-tar": true,
	"application/x-xz": true, "application/zstd": true, "application/octet-stream": true,
}

// importVolume makes a volume from the archive in the request's body, which is read once, as it arrives, into a private file and checked
// before it is used. `name` (a query parameter) is the new volume's name.
func (h *Handler) importVolume(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	v, ok := h.volumesPerson(w, r)
	if !ok {
		return
	}
	// The daemon tells how the archive is packed from its bytes, never from this; the list is the types a client may say it is.
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || !archiveTypes[mt] {
		response.Error(w, http.StatusUnsupportedMediaType, "Content-Type must be application/gzip, application/x-tar, application/x-xz, application/zstd or application/octet-stream", nil)
		return
	}
	if r.ContentLength > h.d.MaxUploadBytes {
		response.Error(w, http.StatusRequestEntityTooLarge, "the archive is larger than the daemon takes", nil)
		return
	}
	vol := r.URL.Query().Get("name")
	if vol != "" && !api.ValidName(vol) {
		response.InvalidField(w, "/name", "not a valid volume name")
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.d.MaxUploadBytes)
	out, err := v.Import(r.Context(), p["env"], vol, body, h.d.MaxUploadBytes, h.volumesBy())
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.Is(err, volumes.ErrTooLarge) || errors.As(err, &tooBig) {
			response.Error(w, http.StatusRequestEntityTooLarge, "the archive is larger than the daemon takes", nil)
			return
		}
		h.volumeFail(w, r, err)
		return
	}
	response.Sync(w, out)
}
