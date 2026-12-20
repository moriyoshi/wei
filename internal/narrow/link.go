package narrow

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/netframe"
)

// LinkRequest is the body of POST .../link: what the node of the other network
// is, so that the machine can be given an interface that matches it.
type LinkRequest struct {
	// Addrs are the node's addresses on the network, as bare addresses.
	Addrs []string `json:"addrs"`
	// DNSDomains are the domains whose names the network's resolver answers;
	// used only when the machine's rule allows names.
	DNSDomains []string `json:"dns_domains,omitempty"`
}

// maxLinkBody bounds the request body: the program is trusted less than the
// daemon.
const maxLinkBody = 4 << 10

// ReadyDelay is how long the daemon waits for a machine's agent.
const linkOpenTimeout = 30 * time.Second

func (h *Handler) link(w http.ResponseWriter, r *http.Request, env, machine string) {
	rule, ok := h.rule(w, r, env, machine)
	if !ok {
		return
	}
	if rule.Link == nil {
		refuse(w, http.StatusForbidden, "link", "the machine %q of environment %q has no network link enabled", machine, env)
		return
	}
	var req LinkRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxLinkBody)).Decode(&req); err != nil {
		refuse(w, http.StatusBadRequest, "body", "the request needs a JSON body: %v", err)
		return
	}
	cfg := agentapi.LinkConfig{Addrs: req.Addrs}
	// The addresses are checked here as well as in the machine: what the
	// program says is not passed on unchecked.
	for _, s := range req.Addrs {
		a, err := netip.ParseAddr(s)
		if err != nil || !netframe.InTailnet(a) {
			refuse(w, http.StatusBadRequest, "addrs", "%q is not an address in the network's ranges", s)
			return
		}
	}
	if rule.Link.DNS && len(req.DNSDomains) > 0 {
		cfg.DNS = &agentapi.LinkDNS{Server: netframe.MagicDNSv4.String(), Domains: req.DNSDomains}
	}
	if r.Header.Get("Upgrade") != "tcp" {
		refuse(w, http.StatusBadRequest, "Upgrade", "this request needs the header Upgrade: tcp")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		refuse(w, http.StatusInternalServerError, "", "the connection can't be taken over")
		return
	}
	// One program at a time per machine: a newer one replaces the older (in the
	// machine), and the older one's connection ends.
	ctx, cancel := contextWithTimeout(r, linkOpenTimeout)
	g, err := h.o.Engine.OpenLink(ctx, env, machine, cfg)
	cancel()
	if err != nil {
		refuse(w, engineStatus(err), "link", "%v", err)
		return
	}
	// What the agent says of names is passed on in the answer's headers, so that people can be told.
	var extra string
	if lr, ok := h.o.Engine.(engine.LinkReporter); ok {
		sctx, scancel := contextWithTimeout(r, 5*time.Second)
		if st, err := lr.LinkStatus(sctx, env, machine); err == nil {
			extra = "Link-DNS: " + tidy(st.DNS) + "\r\n"
			if len(st.Warnings) > 0 {
				extra += "Link-Warnings: " + tidy(strings.Join(st.Warnings, "; ")) + "\r\n"
			}
		}
		scancel()
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		g.Close()
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n" + extra + "\r\n"))
	h.log.Info("link opened", "node", Node(env, machine))
	var local io.Reader = conn
	if brw != nil && brw.Reader.Buffered() > 0 {
		local = io.MultiReader(io.LimitReader(brw.Reader, int64(brw.Reader.Buffered())), conn)
	}
	Join(r.Context(), local, conn, g)
	h.log.Info("link closed", "node", Node(env, machine))
}

// unlink takes a machine's link away. It is allowed for any machine, enabled
// or not, because it is how a machine that is no longer enabled loses it; it
// removes only what the agent made, and says the same for a machine that
// does not exist.
func (h *Handler) unlink(w http.ResponseWriter, r *http.Request, env, machine string) {
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	err := h.o.Engine.RemoveLink(ctx, env, machine)
	var ee *engine.Error
	if err != nil && !(errors.As(err, &ee) && ee.Kind == engine.KindNotFound) {
		refuse(w, engineStatus(err), "link", "%v", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
