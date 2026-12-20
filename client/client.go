// Package client is a Go client for the provisioning API (api/openapi.yaml).
//
// It talks over the daemon's Unix socket (NewUnix), over HTTPS through incusd
// when the IncusOS API is enabled (NewHTTPS, with an Incus client
// certificate), or to the web UI's loopback listener (NewHTTP, with a session
// token). Calls that start a long operation return an *Operation that can be
// followed live; following survives dropped connections by resuming with
// Last-Event-ID.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/api"
)

const apiPrefix = "/wei/1.0"

// maxResponse bounds a JSON response read into memory.
const maxResponse = 64 << 20

// Client calls the API. It is safe for concurrent use.
type Client struct {
	base   string // scheme://host + API prefix
	origin string // scheme://host, sent as Origin to the web UI's WebSocket
	hc     *http.Client
	token  string
	retry  RetryPolicy
}

// Option customises a Client.
type Option func(*Client)

// WithToken sends a web UI session token as `Authorization: Bearer`.
func WithToken(token string) Option { return func(c *Client) { c.token = token } }

// WithHTTPClient replaces the HTTP client (and so the transport).
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithRetryPolicy sets how event streams reconnect.
func WithRetryPolicy(p RetryPolicy) Option { return func(c *Client) { c.retry = p.withDefaults() } }

func newClient(base, origin string, hc *http.Client, opts []Option) *Client {
	c := &Client{base: base, origin: origin, hc: hc, retry: RetryPolicy{}.withDefaults()}
	for _, o := range opts {
		o(c)
	}
	return c
}

// NewUnix connects to the daemon's Unix socket
// (/run/wei/api.socket). Access is by file permission.
func NewUnix(socketPath string, opts ...Option) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
		DisableCompression: true,
	}
	// The host name is a placeholder: the dialer ignores it.
	return newClient("http://wei"+apiPrefix, "http://wei", &http.Client{Transport: tr}, opts)
}

// NewHTTP connects to a plain HTTP base URL such as the web UI listener
// (http://127.0.0.1:8460). Use WithToken for the session.
func NewHTTP(baseURL string, opts ...Option) *Client {
	baseURL = strings.TrimRight(baseURL, "/")
	return newClient(baseURL+apiPrefix, baseURL, &http.Client{Transport: &http.Transport{DisableCompression: true}}, opts)
}

// NewHTTPS connects through incusd (https://HOST:8443/os/wei/1.0 when
// the IncusOS API is enabled). addr is "host:port"; tlsConfig carries the
// Incus client certificate (see TLSConfig).
func NewHTTPS(addr string, tlsConfig *tls.Config, opts ...Option) *Client {
	tr := &http.Transport{TLSClientConfig: tlsConfig, DisableCompression: true}
	return newClient("https://"+addr+"/os"+apiPrefix, "https://"+addr, &http.Client{Transport: tr}, opts)
}

// TLSConfig builds a client configuration for NewHTTPS. incusd's certificate
// is self-signed and usually has no name matching the address, so the server is
// authenticated by pinning: its certificate must equal serverCertPEM exactly.
func TLSConfig(clientCertPEM, clientKeyPEM, serverCertPEM []byte) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(clientCertPEM, clientKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("client certificate: %w", err)
	}
	var pinned [][]byte
	for rest := serverCertPEM; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			pinned = append(pinned, block.Bytes)
		}
	}
	if len(pinned) == 0 {
		return nil, errors.New("server certificate: no PEM certificate found")
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		// Verification is replaced by the exact pin below; skipping the
		// default checks is what lets a nameless self-signed cert work.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("server presented no certificate")
			}
			for _, p := range pinned {
				if bytes.Equal(p, raw[0]) {
					return nil
				}
			}
			return errors.New("server certificate does not match the pinned certificate")
		},
	}, nil
}

// --- Errors ---------------------------------------------------------------

// Error is an error response from the server.
type Error struct {
	StatusCode int
	Message    string
	// Fields lists the invalid fields of a 400.
	Fields api.FieldErrors
	// Operation is the holder of a busy machine, for a 409.
	Operation string
	// Code is the machine-readable reason of the errors that have one
	// (api.CodeScreenInUse, api.CodeScreenUnavailable).
	Code string
	// Received is, for api.CodeUploadOffset, how far an upload in pieces got.
	Received *int64
}

func (e *Error) Error() string {
	s := fmt.Sprintf("%s (HTTP %d)", e.Message, e.StatusCode)
	if len(e.Fields) > 0 {
		s += ": " + e.Fields.Error()
	}
	return s
}

func statusIs(err error, code int) bool {
	var e *Error
	return errors.As(err, &e) && e.StatusCode == code
}

// IsNotFound reports whether err is a 404.
func IsNotFound(err error) bool { return statusIs(err, http.StatusNotFound) }

// IsConflict reports whether err is a 409.
func IsConflict(err error) bool { return statusIs(err, http.StatusConflict) }

// IsInvalid reports whether err is a 400.
func IsInvalid(err error) bool { return statusIs(err, http.StatusBadRequest) }

// IsUnauthorized reports whether err is a 401.
func IsUnauthorized(err error) bool { return statusIs(err, http.StatusUnauthorized) }

// IsForbidden reports whether err is a 403.
func IsForbidden(err error) bool { return statusIs(err, http.StatusForbidden) }

// IsScreenInUse reports whether err is the 409 for a console that is open in
// another session; opening it again with take_over ends that session.
func IsScreenInUse(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.StatusCode == http.StatusConflict && e.Code == api.CodeScreenInUse
}

// IsScreenUnavailable reports whether err is the 409 for a screen the
// machine's state or settings don't allow; the message says why.
func IsScreenUnavailable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.StatusCode == http.StatusConflict && e.Code == api.CodeScreenUnavailable
}

// BusyOperation returns the operation that holds a machine, if err is the 409
// for a busy machine.
func BusyOperation(err error) (string, bool) {
	var e *Error
	if errors.As(err, &e) && e.StatusCode == http.StatusConflict && e.Operation != "" {
		return e.Operation, true
	}
	return "", false
}

func errorFromResponse(resp *http.Response, body []byte) *Error {
	var env api.ErrorEnvelope
	if json.Unmarshal(body, &env) == nil && env.Type == "error" {
		e := &Error{StatusCode: resp.StatusCode, Message: env.Error}
		if env.Metadata != nil {
			e.Fields, e.Operation, e.Code, e.Received = env.Metadata.Fields, env.Metadata.Operation, env.Metadata.Code, env.Metadata.Received
		}
		return e
	}
	// A proxy or something else answered.
	msg := strings.TrimSpace(string(body))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &Error{StatusCode: resp.StatusCode, Message: msg}
}

// --- Requests -------------------------------------------------------------

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// do sends a JSON request and decodes the envelope's metadata into out.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	ct := ""
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ct = bytes.NewReader(data), "application/json"
	}
	req, err := c.newRequest(ctx, method, path, body, ct)
	if err != nil {
		return err
	}
	return c.send(req, out)
}

func (c *Client) send(req *http.Request, out any) error {
	_, err := c.sendStatus(req, out)
	return err
}

// sendStatus is send that also says the HTTP status of a successful answer (200 or 201).
func (c *Client) sendStatus(req *http.Request, out any) (int, error) {
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, errorFromResponse(resp, data)
	}
	var env api.SyncEnvelope
	if err := json.Unmarshal(data, &env); err != nil || env.Type != "sync" {
		return resp.StatusCode, &Error{StatusCode: resp.StatusCode, Message: "unexpected response from the server"}
	}
	if out == nil || len(env.Metadata) == 0 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, json.Unmarshal(env.Metadata, out)
}

func (c *Client) startOp(ctx context.Context, method, path string, in any) (*Operation, error) {
	var op api.Operation
	if err := c.do(ctx, method, path, in, &op); err != nil {
		return nil, err
	}
	return &Operation{Operation: op, c: c}, nil
}

func envPath(env string) string { return "/environments/" + neturl.PathEscape(env) }

func machinePath(env, machine string) string {
	return envPath(env) + "/machines/" + neturl.PathEscape(machine)
}

func snapshotPath(env, machine, name string) string {
	return machinePath(env, machine) + "/snapshots/" + neturl.PathEscape(name)
}

// --- Server and environments ----------------------------------------------

// Server returns server and host information.
func (c *Client) Server(ctx context.Context) (api.Server, error) {
	var s api.Server
	err := c.do(ctx, "GET", "/", nil, &s)
	return s, err
}

// ListEnvironments is `vagrant global-status`.
func (c *Client) ListEnvironments(ctx context.Context) ([]api.Environment, error) {
	var out []api.Environment
	err := c.do(ctx, "GET", "/environments", nil, &out)
	return out, err
}

// GetEnvironment is `vagrant status`.
func (c *Client) GetEnvironment(ctx context.Context, env string) (api.Environment, error) {
	var out api.Environment
	err := c.do(ctx, "GET", envPath(env), nil, &out)
	return out, err
}

// PutEnvironment stores the resolved spec. Safe to repeat. A 400 carries every
// problem in Error.Fields.
func (c *Client) PutEnvironment(ctx context.Context, env string, spec api.EnvironmentSpec) (api.Environment, error) {
	var out api.Environment
	err := c.do(ctx, "PUT", envPath(env), spec, &out)
	return out, err
}

// GetEnvironmentSpec returns the stored spec with sensitive values redacted.
func (c *Client) GetEnvironmentSpec(ctx context.Context, env string) (api.EnvironmentSpec, error) {
	var out api.EnvironmentSpec
	err := c.do(ctx, "GET", envPath(env)+"/spec", nil, &out)
	return out, err
}

// DeleteEnvironment forgets an environment with no machines left. The daemon refuses it (naming `volumes`) when the environment has
// volumes: RemoveEnvironment says what becomes of them.
func (c *Client) DeleteEnvironment(ctx context.Context, env string) error {
	return c.do(ctx, "DELETE", envPath(env), nil, nil)
}

// RemoveEnvironment forgets an environment with no machines left, and keeps its volumes ("keep") or deletes them ("delete").
func (c *Client) RemoveEnvironment(ctx context.Context, env, volumes string) error {
	return c.do(ctx, "DELETE", envPath(env)+"?volumes="+neturl.QueryEscape(volumes), nil, nil)
}

// Up is `vagrant up`. A nil request means the defaults.
func (c *Client) Up(ctx context.Context, env string, req *api.ProvisioningRequest) (*Operation, error) {
	r := api.NewProvisioningRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", envPath(env)+"/:up", r)
}

// RestartApp restarts the application that a machine's box launches (`wei app restart`) and waits for it to answer again, as the operation
// `app_restart`.
func (c *Client) RestartApp(ctx context.Context, env, machine string) (*Operation, error) {
	return c.startOp(ctx, "POST", machinePath(env, machine)+"/:restart-app", api.RestartAppRequest{})
}

// Reload is `vagrant reload`.
func (c *Client) Reload(ctx context.Context, env string, req *api.ProvisioningRequest) (*Operation, error) {
	r := api.NewProvisioningRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", envPath(env)+"/:reload", r)
}

// Provision is `vagrant provision`.
func (c *Client) Provision(ctx context.Context, env string, req *api.ProvisionRequest) (*Operation, error) {
	r := api.NewProvisionRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", envPath(env)+"/:provision", r)
}

// Halt is `vagrant halt`.
func (c *Client) Halt(ctx context.Context, env string, req *api.StoppingRequest) (*Operation, error) {
	r := api.NewStoppingRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", envPath(env)+"/:halt", r)
}

// Destroy is `vagrant destroy`.
func (c *Client) Destroy(ctx context.Context, env string, req *api.StoppingRequest) (*Operation, error) {
	r := api.NewStoppingRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", envPath(env)+"/:destroy", r)
}

// Suspend is `vagrant suspend`.
func (c *Client) Suspend(ctx context.Context, env string, machines ...string) (*Operation, error) {
	return c.startOp(ctx, "POST", envPath(env)+"/:suspend", selection(machines))
}

// Resume is `vagrant resume`.
func (c *Client) Resume(ctx context.Context, env string, machines ...string) (*Operation, error) {
	return c.startOp(ctx, "POST", envPath(env)+"/:resume", selection(machines))
}

func selection(machines []string) api.SelectionRequest {
	var r api.SelectionRequest
	for _, m := range machines {
		r.Machines = append(r.Machines, api.Name(m))
	}
	return r
}

// --- Machines and snapshots -----------------------------------------------

// GetMachine returns a machine's details, including ports (`vagrant port`).
func (c *Client) GetMachine(ctx context.Context, env, machine string) (api.Machine, error) {
	var out api.Machine
	err := c.do(ctx, "GET", machinePath(env, machine), nil, &out)
	return out, err
}

// SSHKey gives the machine's private key. Only this call returns it: SSHConfig, the machine and its events never hold it.
func (c *Client) SSHKey(ctx context.Context, env, machine string) (api.SSHKey, error) {
	var out api.SSHKey
	err := c.do(ctx, "GET", machinePath(env, machine)+"/ssh-key", nil, &out)
	return out, err
}

// SSHConfig is `vagrant ssh-config` without the key: host, port, user and host keys. SSHKey gives the key.
func (c *Client) SSHConfig(ctx context.Context, env, machine string) (api.SSHConfig, error) {
	var out api.SSHConfig
	err := c.do(ctx, "GET", machinePath(env, machine)+"/ssh-config", nil, &out)
	return out, err
}

// SignInPassword gives the user and password of a Windows machine's console sign-in. The daemon refuses it from
// an MCP token and from plain http; this client reaches it over the Unix socket or a signed-in session.
func (c *Client) SignInPassword(ctx context.Context, env, machine string) (api.SignInPassword, error) {
	var out api.SignInPassword
	err := c.do(ctx, "GET", machinePath(env, machine)+"/sign-in", nil, &out)
	return out, err
}

// ResetSignIn makes a new password for the machine's user and turns automatic sign-in on. The answer has no password.
func (c *Client) ResetSignIn(ctx context.Context, env, machine string) (api.ConsoleSignIn, error) {
	var out api.ConsoleSignIn
	err := c.do(ctx, "POST", machinePath(env, machine)+"/:reset-sign-in", nil, &out)
	return out, err
}

// UpdateAgent starts replacing the machine's guest agent at once ("Update now"); force goes on although a terminal is open on
// a Windows machine. The answer is the state of the update when the call returns.
func (c *Client) UpdateAgent(ctx context.Context, env, machine string, force bool) (api.AgentUpdate, error) {
	var out api.AgentUpdate
	err := c.do(ctx, "POST", machinePath(env, machine)+"/:update-agent", api.UpdateAgentRequest{Force: force}, &out)
	return out, err
}

// UploadToMachine copies a stored upload into a running machine.
func (c *Client) UploadToMachine(ctx context.Context, env, machine string, req api.UploadRequest) (*Operation, error) {
	return c.startOp(ctx, "POST", machinePath(env, machine)+"/:upload", req)
}

// Package is `vagrant package`.
func (c *Client) Package(ctx context.Context, env, machine string, box string) (*Operation, error) {
	return c.startOp(ctx, "POST", machinePath(env, machine)+"/:package", api.PackageRequest{Box: api.BoxName(box)})
}

// PackageRequest packages a machine as the request says: a running one with Live (a snapshot of it, crash-consistent) or StopFirst (halted
// first), and with the plugins the box suggests.
func (c *Client) PackageRequest(ctx context.Context, env, machine string, req api.PackageRequest) (*Operation, error) {
	return c.startOp(ctx, "POST", machinePath(env, machine)+"/:package", req)
}

// ListSnapshots is `vagrant snapshot list`.
func (c *Client) ListSnapshots(ctx context.Context, env, machine string) ([]api.Snapshot, error) {
	var out []api.Snapshot
	err := c.do(ctx, "GET", machinePath(env, machine)+"/snapshots", nil, &out)
	return out, err
}

// SaveSnapshot is `vagrant snapshot save`.
func (c *Client) SaveSnapshot(ctx context.Context, env, machine, name string, force bool) (*Operation, error) {
	return c.startOp(ctx, "PUT", snapshotPath(env, machine, name), api.SnapshotSaveRequest{Force: force})
}

// RestoreSnapshot is `vagrant snapshot restore`. A nil request starts the
// machine afterwards and runs provisioners as `auto`.
func (c *Client) RestoreSnapshot(ctx context.Context, env, machine, name string, req *api.SnapshotRestoreRequest) (*Operation, error) {
	r := api.NewSnapshotRestoreRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", snapshotPath(env, machine, name)+"/:restore", r)
}

// DeleteSnapshot is `vagrant snapshot delete`.
func (c *Client) DeleteSnapshot(ctx context.Context, env, machine, name string) (*Operation, error) {
	return c.startOp(ctx, "DELETE", snapshotPath(env, machine, name), nil)
}

func envSnapshotPath(env, name string) string {
	return envPath(env) + "/snapshots/" + neturl.PathEscape(name)
}

// ListEnvironmentSnapshots is `vagrant snapshot list` without a machine: the
// snapshot names across the environment's machines.
func (c *Client) ListEnvironmentSnapshots(ctx context.Context, env string) ([]api.EnvironmentSnapshot, error) {
	var out []api.EnvironmentSnapshot
	err := c.do(ctx, "GET", envPath(env)+"/snapshots", nil, &out)
	return out, err
}

// SaveEnvironmentSnapshot is `vagrant snapshot save` without a machine. A nil
// request covers every machine that exists and pauses the running ones.
func (c *Client) SaveEnvironmentSnapshot(ctx context.Context, env, name string, req *api.EnvSnapshotSaveRequest) (*Operation, error) {
	r := api.NewEnvSnapshotSaveRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "PUT", envSnapshotPath(env, name), r)
}

// RestoreEnvironmentSnapshot is `vagrant snapshot restore` without a machine.
// A nil request restores every machine, starts them and runs provisioners as
// `auto`.
func (c *Client) RestoreEnvironmentSnapshot(ctx context.Context, env, name string, req *api.EnvSnapshotRestoreRequest) (*Operation, error) {
	r := api.NewEnvSnapshotRestoreRequest()
	if req != nil {
		r = *req
	}
	return c.startOp(ctx, "POST", envSnapshotPath(env, name)+"/:restore", r)
}

// DeleteEnvironmentSnapshot is `vagrant snapshot delete` without a machine.
func (c *Client) DeleteEnvironmentSnapshot(ctx context.Context, env, name string) (*Operation, error) {
	return c.startOp(ctx, "DELETE", envSnapshotPath(env, name), nil)
}

// --- Boxes and uploads ----------------------------------------------------

// ListBoxes is `vagrant box list`.
func (c *Client) ListBoxes(ctx context.Context) ([]api.Box, error) {
	var out []api.Box
	err := c.do(ctx, "GET", "/boxes", nil, &out)
	return out, err
}

// AddBox is `vagrant box add`.
func (c *Client) AddBox(ctx context.Context, req api.BoxAdd) (*Operation, error) {
	if req.Type == "" {
		req.Type = api.MachineContainer
	}
	return c.startOp(ctx, "POST", "/boxes", req)
}

// RemoveBox is `vagrant box remove`; id is Box.ID.
func (c *Client) RemoveBox(ctx context.Context, id string) (*Operation, error) {
	return c.startOp(ctx, "DELETE", "/boxes/"+neturl.PathEscape(id), nil)
}

// SetBoxSuggestedPlugins is `PUT /boxes/{id}/suggested-plugins`: the box suggests these plugins from now on (an empty list: none). A suggestion
// turns nothing on. The box is returned as ListBoxes shows it.
func (c *Client) SetBoxSuggestedPlugins(ctx context.Context, id string, plugins []string) (api.Box, error) {
	if plugins == nil {
		plugins = []string{}
	}
	var out api.Box
	err := c.do(ctx, "PUT", "/boxes/"+neturl.PathEscape(id)+"/suggested-plugins", api.BoxSuggestedPlugins{SuggestedPlugins: plugins}, &out)
	return out, err
}

// LaunchBox makes an environment with one machine, both named req.Name, from
// the box with this ID (Box.ID), and brings it up. The operation is that
// environment's `up`. A 409 means the name is taken; a 404, that there is no
// such box.
func (c *Client) LaunchBox(ctx context.Context, id string, req api.BoxLaunch) (*Operation, error) {
	return c.startOp(ctx, "POST", "/boxes/"+neturl.PathEscape(id)+"/:launch", req)
}

// AddMachine adds one machine, made from the box with req.Box as its id, to an environment that a launch made, and brings that machine up. The
// operation is `up` for that machine. A 409 says why the environment takes no machine (code machines_from_vagrantfile, environment_not_launched); a
// 400 names the field; a 404, that there is no such environment or box.
func (c *Client) AddMachine(ctx context.Context, env string, req api.MachineAdd) (*Operation, error) {
	return c.startOp(ctx, "POST", "/environments/"+neturl.PathEscape(env)+"/:add-machine", req)
}

// Upload streams body (a tar archive for file provisioners, or any file for a
// box) to the server. contentType is "application/x-tar" or
// "application/octet-stream". Identical content returns the same ID.
func (c *Client) Upload(ctx context.Context, body io.Reader, contentType string) (api.UploadResult, error) {
	req, err := c.newRequest(ctx, "POST", "/uploads", body, contentType)
	if err != nil {
		return api.UploadResult{}, err
	}
	var out api.UploadResult
	err = c.send(req, &out)
	return out, err
}

// --- Operations -----------------------------------------------------------

// ListOperations returns recent operations, newest first. Empty env means all;
// zero limit means the server's default.
func (c *Client) ListOperations(ctx context.Context, env string, limit int) ([]api.Operation, error) {
	return c.ListMachineOperations(ctx, env, "", limit)
}

// ListMachineOperations is ListOperations for the operations that covered one machine of env (machine "": all of them).
// The daemon filters before it applies the limit, so an old operation of the machine is found however many newer ones
// other machines have.
func (c *Client) ListMachineOperations(ctx context.Context, env, machine string, limit int) ([]api.Operation, error) {
	q := neturl.Values{}
	if env != "" {
		q.Set("environment", env)
	}
	if machine != "" {
		q.Set("machine", machine)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/operations"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out []api.Operation
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// GetOperation returns one operation.
func (c *Client) GetOperation(ctx context.Context, id string) (api.Operation, error) {
	var out api.Operation
	err := c.do(ctx, "GET", "/operations/"+neturl.PathEscape(id), nil, &out)
	return out, err
}

// CancelOperation asks a running operation to stop (Ctrl-C). It returns at
// once; follow the operation to see it end as cancelled.
func (c *Client) CancelOperation(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/operations/"+neturl.PathEscape(id), nil, nil)
}

// Operation is a started operation.
type Operation struct {
	api.Operation
	c *Client
}

// Operation wraps an operation ID, for example one found with ListOperations.
func (c *Client) Operation(op api.Operation) *Operation { return &Operation{Operation: op, c: c} }

// Cancel stops the operation.
func (o *Operation) Cancel(ctx context.Context) error { return o.c.CancelOperation(ctx, o.ID) }

// Follow calls fn for every event from the beginning, reconnecting with
// Last-Event-ID if the connection drops, and returns the operation's final
// state once it is done. If fn returns an error, following stops with it.
func (o *Operation) Follow(ctx context.Context, fn func(api.OperationEvent) error) (api.Operation, error) {
	return o.c.FollowOperation(ctx, o.ID, fn)
}

// FailedError is returned by Wait when the operation didn't succeed.
type FailedError struct{ Operation api.Operation }

func (e *FailedError) Error() string {
	if e.Operation.Error != "" {
		return fmt.Sprintf("operation %s %s: %s", e.Operation.Action, e.Operation.Status, e.Operation.Error)
	}
	return fmt.Sprintf("operation %s %s", e.Operation.Action, e.Operation.Status)
}

// Wait follows the operation to its end, discarding events. It returns a
// *FailedError unless the operation succeeded.
func (o *Operation) Wait(ctx context.Context) (api.Operation, error) {
	final, err := o.Follow(ctx, nil)
	if err != nil {
		return final, err
	}
	if final.Status != api.OpSucceeded {
		return final, &FailedError{Operation: final}
	}
	return final, nil
}

// --- Sessions -------------------------------------------------------------

// CreateLoginLink asks for a one-time web UI link. Unix socket only.
func (c *Client) CreateLoginLink(ctx context.Context) (api.LoginLink, error) {
	return c.CreateLoginLinkFor(ctx, "")
}

// CreateLoginLinkFor asks for a link at url, which must be one of the public
// URLs or the loopback address; "" lets the daemon choose. Unix socket only.
func (c *Client) CreateLoginLinkFor(ctx context.Context, url string) (api.LoginLink, error) {
	var out api.LoginLink
	path := "/login-links"
	if url != "" {
		path += "?url=" + neturl.QueryEscape(url)
	}
	err := c.do(ctx, "POST", path, nil, &out)
	return out, err
}

// ListPublicURLs returns the addresses besides loopback at which the web UI
// is accepted. Unix socket only.
func (c *Client) ListPublicURLs(ctx context.Context) ([]api.PublicURL, error) {
	var out []api.PublicURL
	err := c.do(ctx, "GET", "/public-urls", nil, &out)
	return out, err
}

// AddPublicURL accepts the web UI at url for ttl (the daemon's default when
// zero), or moves the expiry of one added before. Sessions already bound to
// it are kept. Unix socket only.
func (c *Client) AddPublicURL(ctx context.Context, url string, ttl time.Duration) (api.PublicURL, error) {
	var out api.PublicURL
	err := c.do(ctx, "POST", "/public-urls", api.PublicURLRequest{URL: url, TTLSeconds: int(ttl / time.Second)}, &out)
	return out, err
}

// RemovePublicURL stops accepting a run-time public URL. Unix socket only.
func (c *Client) RemovePublicURL(ctx context.Context, url string) error {
	return c.do(ctx, "DELETE", "/public-urls?url="+neturl.QueryEscape(url), nil, nil)
}

// CreateSession swaps a login token for a session token (web UI listener).
func (c *Client) CreateSession(ctx context.Context, loginToken string) (api.Secret, error) {
	var out api.Secret
	err := c.do(ctx, "POST", "/sessions", api.LoginRequest{LoginToken: loginToken}, &out)
	return out, err
}

// DeleteSession logs out.
func (c *Client) DeleteSession(ctx context.Context) error {
	return c.do(ctx, "DELETE", "/sessions/current", nil, nil)
}

// TerminalTicket returns a single-use ticket for OpenTerminal on the web UI
// listener.
func (c *Client) TerminalTicket(ctx context.Context, env, machine string) (api.Secret, error) {
	var out api.Secret
	err := c.do(ctx, "POST", machinePath(env, machine)+"/:terminal-ticket", nil, &out)
	return out, err
}

// IsUnavailable reports whether err means nothing is listening: the socket is
// missing or refuses connections.
func IsUnavailable(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}
