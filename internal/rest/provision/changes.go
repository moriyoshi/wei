package provision

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// listChanges answers GET /changes: the change log, newest first.
func (h *Handler) listChanges(w http.ResponseWriter, r *http.Request, _ params) {
	q := r.URL.Query()
	var query changelog.Query
	if env := q.Get("environment"); env != "" {
		if !api.ValidName(env) {
			response.InvalidField(w, "/environment", "not a valid name")
			return
		}
		query.Environment = env
	}
	if m := q.Get("machine"); m != "" {
		if !api.ValidName(m) {
			response.InvalidField(w, "/machine", "not a valid name")
			return
		}
		if query.Environment == "" {
			response.InvalidField(w, "/environment", "needed with machine: a machine is named in an environment")
			return
		}
		query.Machine = m
	}
	for _, k := range q["kind"] {
		switch k {
		case api.ChangeOperation, api.ChangeVolume, api.ChangeEgressRule, api.ChangeSSHServer, api.ChangeService, api.ChangeUSB, api.ChangeLifecycle, api.ChangePlugin, api.ChangeIncusConfig, api.ChangeFunnel, api.ChangePeerRule:
			query.Kinds = append(query.Kinds, k)
		default:
			response.InvalidField(w, "/kind", "not one of operation, volume, egress-rule, ssh-server, service, usb, lifecycle, plugin, incus-config, funnel, peer-rule")
			return
		}
	}
	if by := q.Get("by"); by != "" {
		if !api.ValidChangeByClass(by) {
			response.InvalidField(w, "/by", "not one of person, vagrantfile, machine, daemon")
			return
		}
		query.ByClass = by
	}
	for _, f := range []struct {
		name string
		into *time.Time
	}{{"since", &query.Since}, {"until", &query.Until}} {
		if s := q.Get(f.name); s != "" {
			t, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				response.InvalidField(w, "/"+f.name, "not a time (RFC 3339)")
				return
			}
			*f.into = t
		}
	}
	query.Cursor = q.Get("cursor")
	query.Limit = 50
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 500 {
			response.InvalidField(w, "/limit", "must be an integer from 1 to 500")
			return
		}
		query.Limit = n
	}
	list, err := h.d.Changes.List(query)
	if errors.Is(err, changelog.ErrBadCursor) {
		response.InvalidField(w, "/cursor", "not a cursor that this log gave")
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, list)
}
