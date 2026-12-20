package egress

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
)

// Cards that ask a person to trust an upstream's authority. When the host's verification of an inspected connection's server fails because it
// does not know the authority that issued the certificate (a company's registry, a development server with its own CA), the connection is
// refused as it always was, and the failure is kept here, as what the server showed: the certificate at the top of the chain it sent, its
// name, its fingerprint. A person who decides to trust it makes it an anchor for that name in the plugin; the card is then gone, and the next
// connection verifies. Nothing a machine says is in a card: the host's own handshake saw it all. The cards are in memory (a restart forgets
// them; the next failure makes them again), at most 16 for an environment, for a day.

const (
	maxUpstreamCards = 16
	upstreamCardTTL  = 24 * time.Hour
	trustViewTTL     = 5 * time.Second
)

// ErrNoUpstreamRequest says that no card has that id.
var ErrNoUpstreamRequest = errors.New("no such request")

type upstreamCard struct {
	provapi.CertUpstreamRequest
	env      string
	machines map[string]bool
	pem      string
}

type upstreamSet struct {
	mu    sync.Mutex
	cards []*upstreamCard
}

func (s *Service) pruneCardsLocked() {
	now := s.now()
	keep := s.cards.cards[:0]
	for _, c := range s.cards.cards {
		if now.Sub(c.LastAt) < upstreamCardTTL {
			keep = append(keep, c)
		}
	}
	s.cards.cards = keep
}

// noteUpstream keeps a failed verification as a card when a person could mend it by trusting an authority: the certificate chain was fine in
// shape and its issuer unknown. Any other failure (a name that does not match, an expired certificate, a key that does not suit a pin) is not
// mended by trusting something, and makes no card.
func (s *Service) noteUpstream(env, machine, host string, port int, err error) {
	var cv *tls.CertificateVerificationError
	if !errors.As(err, &cv) || len(cv.UnverifiedCertificates) == 0 {
		return
	}
	var ua x509.UnknownAuthorityError
	if !errors.As(cv.Err, &ua) {
		return
	}
	top := cv.UnverifiedCertificates[len(cv.UnverifiedCertificates)-1]
	sum := sha256.Sum256(top.Raw)
	fp := hex.EncodeToString(sum[:])
	now := s.now().UTC()
	s.cards.mu.Lock()
	defer s.cards.mu.Unlock()
	s.pruneCardsLocked()
	var inEnv []*upstreamCard
	for _, c := range s.cards.cards {
		if c.env != env {
			continue
		}
		inEnv = append(inEnv, c)
		if c.Host == host && c.Fingerprint == fp {
			c.Attempts++
			c.LastAt = now
			c.machines[machine] = true
			c.Machines = sortedKeys(c.machines)
			c.Port = port
			return
		}
	}
	if len(inEnv) >= maxUpstreamCards {
		// The oldest one makes room: a flood of names does not hide the latest.
		oldest := inEnv[0]
		for _, c := range inEnv {
			if c.LastAt.Before(oldest.LastAt) {
				oldest = c
			}
		}
		s.cards.cards = slices.DeleteFunc(s.cards.cards, func(c *upstreamCard) bool { return c == oldest })
	}
	// Self-signed: its own subject is its issuer and its signature is by its own key (a server certificate with no CA bit is the usual one).
	selfSigned := bytes.Equal(top.RawSubject, top.RawIssuer) && top.CheckSignature(top.SignatureAlgorithm, top.RawTBSCertificate, top.Signature) == nil
	issuer := cleanLog(top.Issuer.String(), 200)
	if selfSigned {
		issuer = ""
	}
	c := &upstreamCard{env: env, machines: map[string]bool{machine: true}, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: top.Raw}))}
	c.CertUpstreamRequest = provapi.CertUpstreamRequest{ID: newID(), Environment: env, Host: cleanLog(host, 253), Port: port, Machines: []string{machine}, Error: cleanLog(ua.Error(), 300),
		Subject: cleanLog(top.Subject.String(), 200), Issuer: issuer, Selfsigned: selfSigned, Fingerprint: fp, NotAfter: top.NotAfter.UTC(), IsCA: top.IsCA,
		Certificate: c.pem, Attempts: 1, FirstAt: now, LastAt: now}
	s.cards.cards = append(s.cards.cards, c)
	go s.notify()
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// UpstreamRequests lists the cards of an environment (all of them for ""), newest first.
func (s *Service) UpstreamRequests(env string) []provapi.CertUpstreamRequest {
	s.cards.mu.Lock()
	defer s.cards.mu.Unlock()
	s.pruneCardsLocked()
	out := []provapi.CertUpstreamRequest{}
	for _, c := range s.cards.cards {
		if env == "" || c.env == env {
			r := c.CertUpstreamRequest
			r.Machines = slices.Clone(c.Machines)
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastAt.After(out[j].LastAt) })
	return out
}

// DecideUpstream answers a card: trust makes the certificate at the top of what the server sent an anchor for the card's name (or the names the
// person gave), dismiss forgets the card (the same failure makes it again). The certificate that is trusted is the one the daemon kept, which
// is the one the person was shown: the request carries no certificate.
func (s *Service) DecideUpstream(ctx context.Context, env, id string, d provapi.CertUpstreamDecision, by string) error {
	s.cards.mu.Lock()
	var card *upstreamCard
	for _, c := range s.cards.cards {
		if c.env == env && c.ID == id {
			card = c
		}
	}
	s.cards.mu.Unlock()
	if card == nil {
		return ErrNoUpstreamRequest
	}
	switch d.Decision {
	case provapi.CertDecisionDismiss:
	case provapi.CertDecisionTrust:
		if s.o.Authority == nil {
			return ErrAuthorityOff
		}
		hosts := d.Hosts
		if len(hosts) == 0 {
			hosts = []string{card.Host}
		}
		actx, cancel := context.WithTimeout(ctx, leafAskTimeout)
		defer cancel()
		a, err := s.o.Authority.AddAnchor(actx, env, provapi.CertAnchorRequest{Certificate: card.pem, Hosts: hosts,
			Note: cleanLog(fmt.Sprintf("trusted from a request: %s presented a certificate from %s", card.Host, card.Subject), provapi.MaxCertNote)}, by)
		if err != nil {
			return err
		}
		s.TrustChanged(env)
		s.audit.Change(env, "trust_upstream", card.Host, "", by, provapi.OutcomeOK, fmt.Sprintf("%q (%s) is trusted for inspected connections to %v", a.Subject, a.Fingerprint[:12], a.Hosts))
	default:
		return &FieldError{Field: "decision", Why: "is trust or dismiss"}
	}
	s.cards.mu.Lock()
	s.cards.cards = slices.DeleteFunc(s.cards.cards, func(c *upstreamCard) bool { return c == card })
	s.cards.mu.Unlock()
	s.notify()
	return nil
}

// ---- the trust the proxy verifies with ----

type trustView struct {
	v  *certauth.Verifier
	at time.Time
}

// TrustChanged drops what the proxy knows of an environment's trust: the next connection reads it again. The handlers call it after a person
// changed it.
func (s *Service) TrustChanged(env string) {
	s.trustMu.Lock()
	delete(s.trusts, env)
	s.trustMu.Unlock()
	s.notify()
}

// verifierOf returns the environment's trust, as read from the plugin less than a few seconds ago.
func (s *Service) verifierOf(ctx context.Context, env string) (*certauth.Verifier, error) {
	s.trustMu.Lock()
	tv, ok := s.trusts[env]
	s.trustMu.Unlock()
	if ok && s.now().Sub(tv.at) < trustViewTTL {
		return tv.v, nil
	}
	if s.o.Authority == nil {
		return nil, ErrAuthorityOff
	}
	actx, cancel := context.WithTimeout(ctx, leafAskTimeout)
	defer cancel()
	t, err := s.o.Authority.Trust(actx, env)
	if err != nil {
		// While the plugin is not running (and the environment serves its cache) the last view is what there is: a person's anchors and pins
		// change only through the plugin, so a connection that is carried from a cached leaf is verified against what was last true.
		if st := s.authStatus(env); ok && !st.Ready() && s.outageServes(env, st) {
			return tv.v, nil
		}
		return nil, err
	}
	v := certauth.NewVerifier(t)
	s.trustMu.Lock()
	s.trusts[env] = trustView{v: v, at: s.now()}
	s.trustMu.Unlock()
	return v, nil
}
