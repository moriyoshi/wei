package certs

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/plugin"
)

// Caller is the plugin service as the client needs it (internal/plugin.Service implements it).
type Caller interface {
	Call(ctx context.Context, env, name string, c plugin.Caller, in api.PluginCallRequest) (api.PluginCallResult, error)
	State(env, name string) (enabled bool, state, reason string)
}

// Client is the daemon's way to the environments' certificate managers: it implements egress.Authority over the plugin service. It keeps no
// state and no key; each call goes through the plugin's dispatcher like any other caller's (its limits, its logs, its supervision).
type Client struct {
	get func() Caller
}

// NewClient returns the client for a plugin service.
func NewClient(svc Caller) *Client { return &Client{get: func() Caller { return svc }} }

// NewLateClient returns a client for a service that is not there yet when it is made: get returns nil until it is (the environments have no
// certificate manager meanwhile).
func NewLateClient(get func() Caller) *Client { return &Client{get: get} }

type absent struct{}

func (absent) Call(context.Context, string, string, plugin.Caller, api.PluginCallRequest) (api.PluginCallResult, error) {
	return api.PluginCallResult{}, plugin.ErrNotEnabled
}
func (absent) State(string, string) (bool, string, string) { return false, api.PluginOff, "" }

func (c *Client) service() Caller {
	if s := c.get(); s != nil {
		return s
	}
	return absent{}
}

var _ egress.Authority = (*Client)(nil)

// Status says whether the environment has the plugin and what state it is in.
func (c *Client) Status(env string) egress.AuthorityStatus {
	enabled, state, reason := c.service().State(env, Name)
	return egress.AuthorityStatus{Enabled: enabled, State: state, Reason: reason}
}

func (c *Client) do(ctx context.Context, env string, who plugin.Caller, method, path, body string, out any) error {
	res, err := c.service().Call(ctx, env, Name, who, api.PluginCallRequest{Method: method, Path: path, Body: body})
	if err != nil {
		var ref *plugin.Refusal
		switch {
		case errors.Is(err, plugin.ErrNotEnabled), errors.Is(err, plugin.ErrUnknown):
			return egress.ErrAuthorityOff
		case errors.As(err, &ref):
			return fmt.Errorf("%w: %s", egress.ErrAuthorityDown, ref.Message)
		}
		return err
	}
	switch {
	case res.Status == 200:
		if out == nil {
			return nil
		}
		if err := json.Unmarshal([]byte(res.Body), out); err != nil {
			return fmt.Errorf("the certs plugin answered with something that can't be read: %w", err)
		}
		return nil
	case res.Status == 400 || res.Status == 404 || res.Status == 409:
		var e struct{ Error, Field, Code string }
		_ = json.Unmarshal([]byte(res.Body), &e)
		if e.Error == "" {
			e.Error = "the certs plugin refused the request"
		}
		if res.Status == 404 && e.Code == "" {
			break
		}
		return &egress.AuthorityError{Field: e.Field, Why: e.Error, Code: e.Code}
	}
	return fmt.Errorf("%w: it answered %d", egress.ErrAuthorityDown, res.Status)
}

var daemon = plugin.Caller{Kind: api.PluginCallerDaemon}

func person(by string) plugin.Caller { return plugin.Caller{Kind: api.PluginCallerPerson, Person: by} }

// Ensure returns the authority, made if there is none.
func (c *Client) Ensure(ctx context.Context, env string) (api.CertAuthority, bool, error) {
	var a EnsureAnswer
	if err := c.do(ctx, env, daemon, "POST", "/v1/ca", "", &a); err != nil {
		return api.CertAuthority{}, false, err
	}
	return a.Authority, a.Changed, nil
}

// Peek returns the authority as it is.
func (c *Client) Peek(ctx context.Context, env string) (api.CertAuthority, error) {
	var a api.CertAuthority
	err := c.do(ctx, env, daemon, "GET", "/v1/ca", "", &a)
	return a, err
}

// Leaf asks for a leaf for name, for the public key the daemon made.
func (c *Client) Leaf(ctx context.Context, env, machine, name string, pub *ecdsa.PublicKey) (*certauth.Leaf, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(certauth.LeafRequest{Name: name, PublicKey: base64.StdEncoding.EncodeToString(der), Machine: machine})
	var l certauth.Leaf
	if err := c.do(ctx, env, daemon, "POST", "/v1/leaf", string(body), &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// Trust returns the anchors and pins.
func (c *Client) Trust(ctx context.Context, env string) (api.CertTrust, error) {
	var t api.CertTrust
	err := c.do(ctx, env, daemon, "GET", "/v1/trust", "", &t)
	return t, err
}

// Rotate makes one CA (certauth.CAEnvironment or certauth.CAInspection) and its issuer again. The environment CA is the root of what Gossip's service
// certificate was signed under: once it is replaced the Gossip plugin, when the environment has it, is asked to get a new certificate at once (the machines'
// certificates are made again by their own agents, which learn of the rotation from the plugin).
func (c *Client) Rotate(ctx context.Context, env, kind, by string) (api.CertAuthority, error) {
	var a EnsureAnswer
	body, _ := json.Marshal(RotateRequest{Kind: kind})
	if err := c.do(ctx, env, person(by), "POST", "/v1/ca/rotate", string(body), &a); err != nil {
		return api.CertAuthority{}, err
	}
	if kind == certauth.CAEnvironment {
		c.renewGossip(ctx, env)
	}
	return a.Authority, nil
}

// renewGossip has the environment's Gossip plugin renew its service certificate now. An environment without Gossip, or with it stopped, has nothing to
// renew. A Gossip that gets the request and can't be served yet keeps asking until it is; one that is not running gets nothing now, and renews at its
// usual time.
func (c *Client) renewGossip(ctx context.Context, env string) {
	if enabled, _, _ := c.service().State(env, api.GossipPlugin); !enabled {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	_, _ = c.service().Call(rctx, env, api.GossipPlugin, daemon, api.PluginCallRequest{Method: "POST", Path: "/v1/renew"})
}

// AddAnchor makes an authority trusted for names.
func (c *Client) AddAnchor(ctx context.Context, env string, req api.CertAnchorRequest, by string) (api.CertAnchor, error) {
	b, _ := json.Marshal(req)
	var a api.CertAnchor
	err := c.do(ctx, env, person(by), "POST", "/v1/trust/anchors", string(b), &a)
	return a, err
}

// AddPin pins a key for names.
func (c *Client) AddPin(ctx context.Context, env string, req api.CertPinRequest, by string) (api.CertPin, error) {
	b, _ := json.Marshal(req)
	var p api.CertPin
	err := c.do(ctx, env, person(by), "POST", "/v1/trust/pins", string(b), &p)
	return p, err
}

// Untrust removes an anchor or a pin; it says whether there was one.
func (c *Client) Untrust(ctx context.Context, env, id, by string) (bool, error) {
	var r struct {
		Removed bool `json:"removed"`
	}
	err := c.do(ctx, env, person(by), "DELETE", "/v1/trust/"+url.PathEscape(id), "", &r)
	return r.Removed, err
}

// Issued reads the issuance log.
func (c *Client) Issued(ctx context.Context, env, kind, name string, since time.Time, limit int) (api.CertIssuedList, error) {
	q := url.Values{}
	if kind != "" {
		q.Set("kind", kind)
	}
	if name != "" {
		q.Set("name", name)
	}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/issued"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var l api.CertIssuedList
	err := c.do(ctx, env, daemon, "GET", path, "", &l)
	if l.Entries == nil {
		l.Entries = []api.CertIssued{}
	}
	return l, err
}

// Authority returns the environment's authority for a person: nothing is made.
func (c *Client) Authority(ctx context.Context, env string) (api.CertAuthority, error) {
	return c.Peek(ctx, env)
}

// ---- the machines' own certificates (phase 4) ----

// Grants returns the machines' grants (the daemon's view, for the zone's DNS).
func (c *Client) Grants(ctx context.Context, env string) ([]api.CertGrant, error) {
	g, _, err := c.GrantsDeclined(ctx, env)
	return g, err
}

// GrantsDeclined returns the grants and, by machine, the hash of the request of its Vagrantfile that a person declined.
func (c *Client) GrantsDeclined(ctx context.Context, env string) ([]api.CertGrant, map[string]string, error) {
	var a GrantsAnswer
	if err := c.do(ctx, env, daemon, "GET", "/v1/grants", "", &a); err != nil {
		return nil, nil, err
	}
	if a.Grants == nil {
		a.Grants = []api.CertGrant{}
	}
	return a.Grants, a.Declined, nil
}

// SetGrant makes the machine's grant what names say, for a person.
func (c *Client) SetGrant(ctx context.Context, env, machine string, names []string, source, by string) (api.CertGrant, error) {
	b, _ := json.Marshal(map[string]any{"names": names, "source": source})
	var g api.CertGrant
	err := c.do(ctx, env, person(by), "PUT", "/v1/grants/"+url.PathEscape(machine), string(b), &g)
	return g, err
}

// RevokeGrant takes the grant away and revokes the certificates the machine holds; it says whether there was a grant.
func (c *Client) RevokeGrant(ctx context.Context, env, machine, by string) (bool, error) {
	var r struct {
		Revoked bool `json:"revoked"`
	}
	err := c.do(ctx, env, person(by), "DELETE", "/v1/grants/"+url.PathEscape(machine), "", &r)
	return r.Revoked, err
}

// DeclineGrant remembers that the request of the machine's Vagrantfile (identified by its hash) was declined.
func (c *Client) DeclineGrant(ctx context.Context, env, machine, hash, by string) error {
	b, _ := json.Marshal(DeclineRequest{Hash: hash})
	return c.do(ctx, env, person(by), "POST", "/v1/grants/"+url.PathEscape(machine)+"/decline", string(b), nil)
}

// Internal lists the internal certificates (a machine's, or every machine's with "") and how many are live and revoked.
func (c *Client) Internal(ctx context.Context, env, machine string) ([]api.CertInternal, int, int, error) {
	path := "/v1/internal"
	if machine != "" {
		path += "?machine=" + url.QueryEscape(machine)
	}
	var a InternalAnswer
	if err := c.do(ctx, env, daemon, "GET", path, "", &a); err != nil {
		return nil, 0, 0, err
	}
	if a.Certificates == nil {
		a.Certificates = []api.CertInternal{}
	}
	return a.Certificates, a.Live, a.Revoked, nil
}

// Issue has a certificate made for a machine, for a person. The answer holds the private key, once, when the plugin made it.
func (c *Client) Issue(ctx context.Context, env string, req api.CertIssueRequest, by string) (api.CertIssueResult, error) {
	b, _ := json.Marshal(PersonIssueRequest{Machine: string(req.Machine), Names: req.Names, CSR: req.CSR, ClientAuth: req.ClientAuth, LifetimeDays: req.LifetimeDays})
	var r api.CertIssueResult
	err := c.do(ctx, env, person(by), "POST", "/v1/internal/person-issue", string(b), &r)
	return r, err
}

// RevokeCert revokes the certificate with the serial.
func (c *Client) RevokeCert(ctx context.Context, env, serial, by string) error {
	b, _ := json.Marshal(RevokeRequest{Serial: serial})
	return c.do(ctx, env, person(by), "POST", "/v1/internal/revoke", string(b), nil)
}

// Policy returns the lifetime policy.
func (c *Client) Policy(ctx context.Context, env string) (api.CertPolicy, error) {
	var p api.CertPolicy
	err := c.do(ctx, env, daemon, "GET", "/v1/policy", "", &p)
	return p, err
}

// SetPolicy sets the lifetime policy.
func (c *Client) SetPolicy(ctx context.Context, env string, days int, by string) (api.CertPolicy, error) {
	b, _ := json.Marshal(api.CertPolicyRequest{LifetimeDays: days})
	var p api.CertPolicy
	err := c.do(ctx, env, person(by), "PUT", "/v1/policy", string(b), &p)
	return p, err
}
