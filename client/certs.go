package client

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
)

func certsPath(env string) string { return envPath(env) + "/certs" }

// Certs is the environment's certificate manager: the plugin's state, the authority (never a key), what the environment trusts of the servers
// it talks to, and the requests that wait for a person.
func (c *Client) Certs(ctx context.Context, env string) (api.CertsOverview, error) {
	var out api.CertsOverview
	err := c.do(ctx, "GET", certsPath(env), nil, &out)
	return out, err
}

// CertCA is one of the environment's two roots (kind: api.CertCAEnvironment or api.CertCAInspection): the certificate, its constraints and its issuer, never a key.
func (c *Client) CertCA(ctx context.Context, env, kind string) (api.CertRoot, error) {
	var out api.CertRoot
	err := c.do(ctx, "GET", certsPath(env)+"/ca/"+url.PathEscape(kind), nil, &out)
	return out, err
}

// RotateCertCA makes one of the two roots and its issuer again. Only a person does this.
func (c *Client) RotateCertCA(ctx context.Context, env, kind string) (api.CertRoot, error) {
	var out api.CertRoot
	err := c.do(ctx, "POST", certsPath(env)+"/ca/"+url.PathEscape(kind)+"/rotate", nil, &out)
	return out, err
}

// CertsIssued reads the issuance log. kind, name and since filter it when they are set; limit 0 is the daemon's default.
func (c *Client) CertsIssued(ctx context.Context, env, kind, name string, since time.Time, limit int) (api.CertIssuedList, error) {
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
	path := certsPath(env) + "/issued"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out api.CertIssuedList
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// AddCertAnchor makes an authority trusted for names. Only a person does this.
func (c *Client) AddCertAnchor(ctx context.Context, env string, req api.CertAnchorRequest) (api.CertAnchor, error) {
	var out api.CertAnchor
	err := c.do(ctx, "POST", certsPath(env)+"/trust/anchors", req, &out)
	return out, err
}

// AddCertPin pins a key for a name. Only a person does this.
func (c *Client) AddCertPin(ctx context.Context, env string, req api.CertPinRequest) (api.CertPin, error) {
	var out api.CertPin
	err := c.do(ctx, "POST", certsPath(env)+"/trust/pins", req, &out)
	return out, err
}

// RemoveCertTrust removes an anchor or a pin (also one that is gone). Only a person does this.
func (c *Client) RemoveCertTrust(ctx context.Context, env, id string) error {
	return c.do(ctx, "DELETE", certsPath(env)+"/trust/"+url.PathEscape(id), nil, nil)
}

// CertRequests lists the requests to trust an upstream's authority.
func (c *Client) CertRequests(ctx context.Context, env string) ([]api.CertUpstreamRequest, error) {
	var out []api.CertUpstreamRequest
	err := c.do(ctx, "GET", certsPath(env)+"/requests", nil, &out)
	return out, err
}

// DecideCertRequest trusts the authority of a request or dismisses it. Only a person does this.
func (c *Client) DecideCertRequest(ctx context.Context, env, id string, d api.CertUpstreamDecision) error {
	return c.do(ctx, "POST", certsPath(env)+"/requests/"+url.PathEscape(id), d, nil)
}

// ClientCerts lists the client certificates the host presents upstream (never a key).
func (c *Client) ClientCerts(ctx context.Context, env string) ([]api.ClientCert, error) {
	var out []api.ClientCert
	err := c.do(ctx, "GET", certsPath(env)+"/client", nil, &out)
	return out, err
}

// ClientCert returns one client certificate with its certificate chain (PEM, public).
func (c *Client) ClientCert(ctx context.Context, env, name string) (api.ClientCert, error) {
	var out api.ClientCert
	err := c.do(ctx, "GET", certsPath(env)+"/client/"+url.PathEscape(name), nil, &out)
	return out, err
}

// ImportClientCert keeps a client certificate and its private key (write-only) under a name. Only a person does this.
func (c *Client) ImportClientCert(ctx context.Context, env string, req api.ClientCertRequest) (api.ClientCert, error) {
	var out api.ClientCert
	err := c.do(ctx, "POST", certsPath(env)+"/client", req, &out)
	return out, err
}

// DeleteClientCert removes a client certificate and its key (also one that is gone). Rules that name it refuse it unless force. Only a person does this.
func (c *Client) DeleteClientCert(ctx context.Context, env, name string, force bool) error {
	path := certsPath(env) + "/client/" + url.PathEscape(name)
	if force {
		path += "?force=true"
	}
	return c.do(ctx, "DELETE", path, nil, nil)
}

// CertGrants lists the machines that may hold certificates (the names each adds to its own), and what the Vagrantfiles ask for that nobody has
// answered.
func (c *Client) CertGrants(ctx context.Context, env string) (api.CertGrants, error) {
	var out api.CertGrants
	err := c.do(ctx, "GET", certsPath(env)+"/grants", nil, &out)
	return out, err
}

// SetCertGrant lets a machine hold certificates for its own names and for names (a label under the zone, a name in it, an address of the
// peers range). It replaces the machine's grant, and revokes what the new one no longer covers. Only a person does this.
func (c *Client) SetCertGrant(ctx context.Context, env, machine string, names []string) (api.CertGrant, error) {
	if names == nil {
		names = []string{}
	}
	var out api.CertGrant
	err := c.do(ctx, "PUT", certsPath(env)+"/grants/"+url.PathEscape(machine), api.CertGrantRequest{Names: names}, &out)
	return out, err
}

// RevokeCertGrant takes a machine's grant away, and revokes every certificate it holds (also a machine that has none). Only a person does this.
func (c *Client) RevokeCertGrant(ctx context.Context, env, machine string) error {
	return c.do(ctx, "DELETE", certsPath(env)+"/grants/"+url.PathEscape(machine), nil, nil)
}

// AdoptCertGrant grants what the machine's Vagrantfile asks for. Only a person does this.
func (c *Client) AdoptCertGrant(ctx context.Context, env, machine string) (api.CertGrant, error) {
	var out api.CertGrant
	err := c.do(ctx, "POST", certsPath(env)+"/grants/"+url.PathEscape(machine)+"/adopt", nil, &out)
	return out, err
}

// DeclineCertGrant declines what the machine's Vagrantfile asks for. Only a person does this.
func (c *Client) DeclineCertGrant(ctx context.Context, env, machine string) error {
	return c.do(ctx, "POST", certsPath(env)+"/grants/"+url.PathEscape(machine)+"/decline", nil, nil)
}

// InternalCerts lists the machines' own certificates that are live (machine "": all).
func (c *Client) InternalCerts(ctx context.Context, env, machine string) (api.CertInternalList, error) {
	path := certsPath(env) + "/internal"
	if machine != "" {
		path += "?machine=" + url.QueryEscape(machine)
	}
	var out api.CertInternalList
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// RevokeCertificate revokes the certificate with the serial (hex). Only a person does this.
func (c *Client) RevokeCertificate(ctx context.Context, env, serial string) error {
	return c.do(ctx, "POST", certsPath(env)+"/internal/"+url.PathEscape(serial)+"/revoke", nil, nil)
}

// IssueCertificate has a certificate made for a machine. The answer holds the private key, once, when the request had no csr. Only a person does this.
func (c *Client) IssueCertificate(ctx context.Context, env string, req api.CertIssueRequest) (api.CertIssueResult, error) {
	var out api.CertIssueResult
	err := c.do(ctx, "POST", certsPath(env)+"/issue", req, &out)
	return out, err
}

// CertPolicy returns how long the machines' certificates last.
func (c *Client) CertPolicy(ctx context.Context, env string) (api.CertPolicy, error) {
	var out api.CertPolicy
	err := c.do(ctx, "GET", certsPath(env)+"/policy", nil, &out)
	return out, err
}

// SetCertPolicy sets how long the machines' certificates last (1 to 90 days). Only a person does this.
func (c *Client) SetCertPolicy(ctx context.Context, env string, days int) (api.CertPolicy, error) {
	var out api.CertPolicy
	err := c.do(ctx, "PUT", certsPath(env)+"/policy", api.CertPolicyRequest{LifetimeDays: days}, &out)
	return out, err
}
