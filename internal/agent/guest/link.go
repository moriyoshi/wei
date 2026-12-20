package guest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/netframe"
)

// The machine's network link (api/link.go). The parts that do not depend on
// the system are here; the interface itself is link_linux.go, and every other
// system refuses (link_other.go).

// errLinkRefused is a refusal that names its field and says why, for the host
// to show as it is.
type errLinkRefused struct{ field, why string }

func (e errLinkRefused) Error() string { return e.field + ": " + e.why }

func linkBad(field, format string, a ...any) error {
	return errLinkRefused{field, fmt.Sprintf(format, a...)}
}

// ValidateLinkConfig checks a configuration and returns it in the form the
// agent keeps: addresses normalised, defaults filled in.
func ValidateLinkConfig(c api.LinkConfig) (api.LinkConfig, error) {
	var out api.LinkConfig
	var have4, have6 bool
	if len(c.Addrs) == 0 || len(c.Addrs) > 2 {
		return out, linkBad("addrs", "one IPv4 and/or one IPv6 address of the network are needed, not %d", len(c.Addrs))
	}
	for _, s := range c.Addrs {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return out, linkBad("addrs", "%q is not an address", s)
		}
		switch {
		case a.Is4() && netframe.TailnetV4.Contains(a) && a != netframe.MagicDNSv4:
			if have4 {
				return out, linkBad("addrs", "two IPv4 addresses")
			}
			have4 = true
		case a.Is6() && !a.Is4In6() && netframe.TailnetV6.Contains(a) && a != netframe.MagicDNSv6:
			if have6 {
				return out, linkBad("addrs", "two IPv6 addresses")
			}
			have6 = true
		default:
			return out, linkBad("addrs", "%s is not in %s or %s (the only ranges the link carries)", a, netframe.TailnetV4, netframe.TailnetV6)
		}
		out.Addrs = append(out.Addrs, a.String())
	}
	out.MTU = c.MTU
	if out.MTU == 0 {
		out.MTU = netframe.MTU
	}
	if out.MTU < 1000 || out.MTU > netframe.MTU {
		return out, linkBad("mtu", "%d is not between 1000 and %d", out.MTU, netframe.MTU)
	}
	if d := c.DNS; d != nil {
		srv, err := netip.ParseAddr(d.Server)
		if err != nil || srv != netframe.MagicDNSv4 && srv != netframe.MagicDNSv6 {
			return out, linkBad("dns.server", "must be %s or %s (the network's own resolver)", netframe.MagicDNSv4, netframe.MagicDNSv6)
		}
		if len(d.Domains) == 0 || len(d.Domains) > 8 {
			return out, linkBad("dns.domains", "between 1 and 8 domains are needed")
		}
		nd := &api.LinkDNS{Server: srv.String()}
		for _, dom := range d.Domains {
			name := strings.TrimPrefix(dom, "~")
			name = strings.TrimSuffix(strings.ToLower(name), ".")
			if err := api.ValidHostname(name); err != nil || !strings.Contains(name, ".") {
				// A name with one label ("com") would send most of the machine's
				// names to the network's resolver; the root "." the same.
				return out, linkBad("dns.domains", "%q is not a domain with at least two labels", dom)
			}
			if strings.HasPrefix(dom, "~") {
				name = "~" + name
			}
			nd.Domains = append(nd.Domains, name)
		}
		out.DNS = nd
	}
	return out, nil
}

func (s *Server) hLinkPut(w http.ResponseWriter, r *http.Request) {
	var c api.LinkConfig
	// A field that this agent does not know is refused, naming it (a newer
	// daemon asking for something an older agent cannot do must not get a 200).
	r.Body = http.MaxBytesReader(w, r.Body, api.MaxJSONBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			fail(w, badf("the link has no field %s", name))
		} else {
			fail(w, badf("invalid JSON: %v", err))
		}
		return
	}
	st, err := s.link.set(c)
	if err != nil {
		linkFail(w, err)
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) hLinkGet(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.link.status()) }

func (s *Server) hLinkDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.link.remove(); err != nil {
		linkFail(w, err)
		return
	}
	writeJSON(w, 200, s.link.status())
}

// hLinkStream takes the connection over and carries the frames until it ends.
func (s *Server) hLinkStream(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.LinkUpgrade) {
		writeErr(w, 400, api.CodeBadRequest, "this request needs the header Upgrade: "+api.LinkUpgrade)
		return
	}
	if !s.link.enabled() {
		writeErr(w, 409, api.CodeConflict, "the machine has no link: PUT "+api.PathLink+" first")
		return
	}
	rc := http.NewResponseController(w)
	conn, brw, err := rc.Hijack()
	if err != nil {
		writeErr(w, 500, api.CodeInternal, "the connection can't be taken over")
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + api.LinkUpgrade + "\r\n\r\n"))
	var rd = conn
	_ = brw
	s.link.attach(rd)
}

func linkFail(w http.ResponseWriter, err error) {
	var ref errLinkRefused
	if errors.As(err, &ref) {
		writeErr(w, 400, api.CodeBadRequest, ref.Error())
		return
	}
	var unsup errLinkUnsupported
	if errors.As(err, &unsup) {
		writeErr(w, 409, api.CodeUnsupported, unsup.Error())
		return
	}
	fail(w, err)
}

// errLinkUnsupported is the refusal of a machine that can't have the link (no
// /dev/net/tun, Windows, another Tailscale in it).
type errLinkUnsupported struct{ msg string }

func (e errLinkUnsupported) Error() string { return e.msg }
