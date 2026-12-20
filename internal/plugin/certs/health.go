package certs

import (
	"fmt"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/plugin"
)

// What the plugin says of its health to the daemon's probe (internal/plugin/health.go): the two roots, their issuers, the issuance log, the trust list.
// The daemon records it and shows it; it changes nothing of what inspection does.
const (
	// rootWarn and issuerWarn: the plugin renews a root with under 30 days left and an issuer with under 30, when the daemon next asks for the
	// authority; one that is nearer to its end than this has not been renewed, and that is what is worth saying.
	rootWarn   = 14 * 24 * time.Hour
	issuerWarn = 7 * 24 * time.Hour
)

func days(d time.Duration) float64 { return float64(int(d.Hours()/24*10)) / 10 }

// certCheck is the check of one certificate of the authority.
func certCheck(name string, c certauth.CertInfo, now time.Time, warn time.Duration) plugin.Check {
	left := c.NotAfter.Sub(now)
	v := days(left)
	ch := plugin.Check{Name: name, State: api.PluginHealthOK, Value: &v, Unit: "days"}
	nb := c.NotBefore
	ch.Since = &nb
	switch {
	case left <= 0:
		ch.State, ch.Detail = api.PluginHealthFailing, fmt.Sprintf("expired on %s", c.NotAfter.UTC().Format("2006-01-02"))
	case left < warn:
		ch.State, ch.Detail = api.PluginHealthDegraded, fmt.Sprintf("expires in %.0f days, and has not been renewed yet", days(left))
	default:
		ch.Detail = fmt.Sprintf("valid until %s", c.NotAfter.UTC().Format("2006-01-02"))
	}
	return ch
}

// report is the plugin's health for the environment env: whether the authority is there and how long its certificates last, whether the log can be
// written, whether the trust list can be read.
func (h *handler) report(env string, now time.Time) plugin.Report {
	rep := plugin.Report{Status: api.PluginHealthOK}
	info, err := h.auth.Info(env, false)
	switch {
	case err != nil:
		for _, n := range []string{"environment-ca", "internal-issuer", "inspection-ca", "inspection-issuer"} {
			rep.Checks = append(rep.Checks, plugin.Check{Name: n, State: api.PluginHealthFailing, Detail: "the authority can't be read: " + err.Error()})
		}
	case !info.Present:
		for _, n := range []string{"environment-ca", "internal-issuer", "inspection-ca", "inspection-issuer"} {
			rep.Checks = append(rep.Checks, plugin.Check{Name: n, State: api.PluginHealthOK, Detail: "there is no authority yet: it is made when the plugin is first asked for it"})
		}
	default:
		rep.Checks = append(rep.Checks, certCheck("environment-ca", info.EnvCA, now, rootWarn), certCheck("internal-issuer", info.Internal, now, issuerWarn),
			certCheck("inspection-ca", info.InspectionCA, now, rootWarn), certCheck("inspection-issuer", info.Issuer, now, issuerWarn))
	}
	live, revoked := h.auth.InternalCount()
	grants := len(h.auth.Grants(env))
	nlive := float64(live)
	rep.Checks = append(rep.Checks, plugin.Check{Name: "internal-certificates", State: api.PluginHealthOK, Value: &nlive, Unit: "certificates",
		Detail: fmt.Sprintf("%d live (%d revoked), %d machines with a grant, lifetime %d days", live, revoked, grants, h.auth.Policy().LifetimeDays)})
	size, writable, lerr := h.auth.Log().Status()
	lv := float64(size)
	lc := plugin.Check{Name: "log", State: api.PluginHealthOK, Value: &lv, Unit: "bytes", Detail: fmt.Sprintf("writable, %d bytes", size)}
	switch {
	case lerr != nil && !writable:
		lc.State, lc.Detail = api.PluginHealthFailing, "the issuance log's folder is not writable: "+lerr.Error()
	case lerr != nil:
		lc.State, lc.Detail = api.PluginHealthFailing, "the issuance log can't be read: "+lerr.Error()
	case size > certauth.MaxLogSize*3/2:
		lc.State, lc.Detail = api.PluginHealthDegraded, fmt.Sprintf("is %d bytes, over the %d it is compacted at", size, certauth.MaxLogSize)
	}
	rep.Checks = append(rep.Checks, lc)
	a, p, terr := h.trust.Check()
	tv := float64(a + p)
	tc := plugin.Check{Name: "trust", State: api.PluginHealthOK, Value: &tv, Unit: "entries", Detail: fmt.Sprintf("readable: %d anchors, %d pins", a, p)}
	if terr != nil {
		tc.State, tc.Value, tc.Unit, tc.Detail = api.PluginHealthFailing, nil, "", "the trust list can't be read: "+terr.Error()
	}
	rep.Checks = append(rep.Checks, tc)
	rep.Status = rep.Worst()
	return rep
}
