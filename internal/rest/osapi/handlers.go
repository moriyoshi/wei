package osapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	iosapi "github.com/lxc/incus-os/incus-osd/api"

	"github.com/moriyoshi/wei/internal/incusapp"
	"github.com/moriyoshi/wei/internal/system"
)

// maxBody bounds request bodies for the endpoints here; they are small JSON
// documents. The mounted provisioning handler sets its own limits.
const maxBody = 1 << 20

// decode reads an optional JSON body. An empty body leaves dst untouched, as
// upstream's countWrapper trick does: several actions are valid without one.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	err := json.NewDecoder(r.Body).Decode(dst)
	if err != nil && !errors.Is(err, io.EOF) {
		badRequest(w, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// decodeAppConfig reads the "config" of a PUT to an application. The body is
// what `show` printed, state included, so state may hold anything; the config
// is decoded strictly. Upstream ignores unknown keys, which here would turn a
// typo such as "pin_current_version" into "false" and silently unpin the
// package, and an empty body would do the same.
func decodeAppConfig(w http.ResponseWriter, r *http.Request) (iosapi.ApplicationIncusConfig, bool) {
	var cfg iosapi.ApplicationIncusConfig
	var body struct {
		Config json.RawMessage `json:"config"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badRequest(w, "invalid request body: "+err.Error())
		return cfg, false
	}
	if len(body.Config) == 0 {
		badRequest(w, "invalid request body: config is required")
		return cfg, false
	}
	dec := json.NewDecoder(bytes.NewReader(body.Config))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		badRequest(w, "invalid config: "+err.Error())
		return cfg, false
	}
	return cfg, true
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	if r.URL.Path != "/" {
		notFound(w)
		return
	}
	reply(w, []string{apiRoot(r)})
}

func (s *Server) root10(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	e := s.o.Host.Environment(r.Context())
	env := map[string]any{
		"hostname":        e.Hostname,
		"machine_id":      e.MachineID,
		"os_name":         e.OSName,
		"os_version":      e.OSVersion,
		"kernel_version":  e.Kernel,
		"system_is_ready": e.SystemIsReady,
		// Lets a probe tell this API from a real incus-osd's.
		system.EnvironmentKey: e.Product,
	}
	if e.Uptime >= 0 {
		env["uptime"] = e.Uptime
	}
	reply(w, map[string]any{"environment": env})
}

// ---- applications ----

func (s *Server) applications(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	urls := []string{}
	if s.o.App.Installed(r.Context()) {
		urls = append(urls, link(r, "applications", incusapp.Name))
	}
	reply(w, urls)
}

// appByName answers 404 for everything but an installed Incus.
func (s *Server) appByName(w http.ResponseWriter, r *http.Request) bool {
	if r.PathValue("name") != incusapp.Name || !s.o.App.Installed(r.Context()) {
		notFound(w)
		return false
	}
	return true
}

func (s *Server) application(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodPut:
	default:
		notImplemented(w)
		return
	}
	if !s.appByName(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		app, err := s.o.App.Get(r.Context())
		if err != nil {
			internalError(w, err)
			return
		}
		reply(w, app)
		return
	}
	cfg, ok := decodeAppConfig(w, r)
	if !ok {
		return
	}
	// Unsupported settings are refused up front, while the client is still
	// connected to hear it.
	if err := incusapp.Validate(cfg); err != nil {
		badRequest(w, err.Error())
		return
	}
	// Reply first, act later: this is the primary application.
	s.later(s.o.ActDelay, "update application config", func(ctx context.Context) error {
		return s.o.App.UpdateConfig(ctx, cfg)
	})
	reply(w, nil)
}

func (s *Server) applicationStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notImplemented(w)
		return
	}
	if !s.appByName(w, r) {
		return
	}
	if err := s.o.App.Start(r.Context()); err != nil {
		internalError(w, err)
		return
	}
	reply(w, nil)
}

func (s *Server) applicationRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notImplemented(w)
		return
	}
	if !s.appByName(w, r) {
		return
	}
	s.later(s.o.ActDelay, "restart application", s.o.App.Restart)
	reply(w, nil)
}

func (s *Server) applicationCheckUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notImplemented(w)
		return
	}
	if !s.appByName(w, r) {
		return
	}
	s.later(s.o.ActDelay, "check for application updates", s.o.App.CheckUpdate)
	reply(w, nil)
}

// applicationStop refuses, as upstream does for the primary application when
// no fallback listener is active: stopping Incus would cut off the very
// connection used to manage it, and nothing here can take over.
func (s *Server) applicationStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notImplemented(w)
		return
	}
	if !s.appByName(w, r) {
		return
	}
	badRequest(w, "the fallback listener must be active before stopping the primary application "+
		"(this host has none)")
}

// ---- services ----

// serviceNames are the services incusd asks about when it believes it is on
// IncusOS. All are reported disabled: there is no way to run them here, and
// "enabled: false" makes incusd refuse OVN, Ceph, LVM and iSCSI with its own
// clear message.
var serviceNames = []string{"ceph", "iscsi", "lvm", "ovn"}

func serviceState(name string) any {
	switch name {
	case "ceph":
		return iosapi.ServiceCeph{Config: iosapi.ServiceCephConfig{Clusters: map[string]iosapi.ServiceCephCluster{}}}
	case "iscsi":
		return iosapi.ServiceISCSI{Config: iosapi.ServiceISCSIConfig{Targets: []iosapi.ServiceISCSITarget{}}}
	case "lvm":
		return iosapi.ServiceLVM{}
	case "ovn":
		return iosapi.ServiceOVN{}
	}
	return nil
}

func (s *Server) services(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	urls := make([]string, 0, len(serviceNames))
	for _, n := range serviceNames {
		urls = append(urls, link(r, "services", n))
	}
	reply(w, urls)
}

func (s *Server) service(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !slices.Contains(serviceNames, name) {
		notFound(w)
		return
	}
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	reply(w, serviceState(name))
}

// ---- system ----

func (s *Server) systemIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	urls := []string{}
	for _, n := range []string{"network", "resources", "security", "storage", "update"} {
		urls = append(urls, link(r, "system", n))
	}
	reply(w, urls)
}

func (s *Server) systemNetwork(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	// incusd treats a failure here as fatal for `incus network list`, so this
	// always answers; Network() returns what it could read.
	reply(w, s.o.Host.Network())
}

func (s *Server) systemResources(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	res, err := s.o.Host.Resources()
	if err != nil {
		internalError(w, err)
		return
	}
	reply(w, res)
}

func (s *Server) systemSecurity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	reply(w, s.o.Host.Security())
}

func (s *Server) systemStorage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	reply(w, s.o.Host.Storage())
}

func (s *Server) systemUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	last, note := s.o.App.UpdateStatus()
	u := iosapi.SystemUpdate{
		// Nothing checks for updates on a schedule here; apt does its own thing.
		Config: iosapi.SystemUpdateConfig{CheckFrequency: "never"},
		State:  iosapi.SystemUpdateState{LastCheck: last, Status: note, NeedsReboot: s.o.Host.NeedsReboot()},
	}
	reply(w, u)
}

// systemUpdateCheck is what incusd calls before a cluster upgrade. Here it
// only looks up versions; installing is up to the operator.
func (s *Server) systemUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notImplemented(w)
		return
	}
	var body struct {
		OSOnly         bool `json:"os_only"`
		SkipSecureBoot bool `json:"skip_secure_boot"`
	}
	if !decode(w, r, &body) {
		return
	}
	s.later(0, "check for updates", s.o.App.CheckUpdate)
	reply(w, nil)
}

func (s *Server) systemPoweroff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || s.o.Power == nil {
		notImplemented(w)
		return
	}
	var body iosapi.SystemNextBootVersion
	if !decode(w, r, &body) {
		return
	}
	// "current" and "oldest" pick between installed OS images, which don't exist here.
	if body.NextBootVersion != "" && body.NextBootVersion != "newest" {
		badRequest(w, "next_boot_version isn't supported on this host")
		return
	}
	s.later(s.o.ActDelay, "power off", s.o.Power.Poweroff)
	reply(w, nil)
}

// ---- debug ----

func (s *Server) debugIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	reply(w, []string{link(r, "debug", "log"), link(r, "debug", "processes")})
}

func (s *Server) debugLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	q := r.URL.Query()
	jq, err := system.ParseJournalQuery(q.Get("unit"), q.Get("boot"), q.Get("entries"), q.Get("since"), q.Get("until"))
	if err != nil {
		badRequest(w, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	entries, err := s.o.Host.Journal(ctx, jq)
	if err != nil {
		internalError(w, err)
		return
	}
	reply(w, entries)
}

func (s *Server) debugProcesses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	out, err := s.o.Host.Processes(r.Context())
	if err != nil {
		internalError(w, err)
		return
	}
	reply(w, out)
}

// ---- licenses ----

func (s *Server) licenses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	urls := []string{}
	if s.o.Licenses != nil {
		for _, n := range s.o.Licenses.Names() {
			urls = append(urls, link(r, "licenses", n))
		}
	}
	reply(w, urls)
}

func (s *Server) license(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		notImplemented(w)
		return
	}
	if s.o.Licenses == nil {
		notFound(w)
		return
	}
	l, ok := s.o.Licenses.Get(r.PathValue("name"))
	if !ok {
		notFound(w)
		return
	}
	reply(w, l)
}
