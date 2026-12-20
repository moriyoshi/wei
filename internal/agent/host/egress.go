package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// ErrEgressUnsupported is the answer of a machine that can't have the proxy (a Windows agent that does not have it yet).
var ErrEgressUnsupported = errors.New("the machine can't have the proxy")

func egressErr(err error) error {
	if errors.Is(err, ErrLinkUnsupported) {
		return fmt.Errorf("%w: %v", ErrEgressUnsupported, err)
	}
	var re *RemoteError
	if errors.As(err, &re) && re.Status == http.StatusNotFound {
		return fmt.Errorf("%w: the agent in the machine has no proxy", ErrAgentTooOld)
	}
	return err
}

// SetEgress sets the machine's proxy up as cfg says, or changes it (api/egress.go).
func (c *Client) SetEgress(ctx context.Context, cfg api.EgressConfig) (*api.EgressStatus, error) {
	var in api.EgressStatus
	if err := c.do(ctx, c.opts.CallTimeout, "PUT", api.PathEgress, nil, cfg, &in); err != nil {
		return nil, egressErr(err)
	}
	return &in, nil
}

// EgressStatus says what the machine's proxy is.
func (c *Client) EgressStatus(ctx context.Context) (*api.EgressStatus, error) {
	var in api.EgressStatus
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.PathEgress, nil, nil, &in); err != nil {
		return nil, egressErr(err)
	}
	return &in, nil
}

// RemoveEgress stops the machine's proxy and makes the agent put back the settings it wrote. It is not an error if there was
// none.
func (c *Client) RemoveEgress(ctx context.Context) error {
	return egressErr(c.do(ctx, c.opts.CallTimeout, "DELETE", api.PathEgress, nil, nil, nil))
}

// EgressControl is the host's end of the control stream: a session in which the agent opens the streams and the host accepts
// them.
type EgressControl = mux.Session

// DialEgressControl opens the control stream over the machine's session and starts the host's end of the nested session (as
// its server). A newer stream replaces an older one in the machine. cfg tunes the nested session.
func (c *Client) DialEgressControl(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	conn, err := c.dialMux(ctx, api.MuxTargetAPI)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(c.opts.CallTimeout))
	req, _ := http.NewRequest("GET", "http://agent"+api.PathEgressControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.EgressUpgrade)
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: opening the control stream: %v", ErrUnreachable, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: opening the control stream: %v", ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: the agent in the machine has no proxy", ErrAgentTooOld)
		}
		return nil, remoteError(resp)
	}
	_ = conn.SetDeadline(time.Time{})
	cfg.Agent = "wei"
	sess, err := mux.Server(br, conn, conn, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: the control session: %v", ErrUnreachable, err)
	}
	return sess, nil
}

// SetEgressCA puts an environment's CA certificate in the machine's trust store, or finds it there already; kind is api.EgressCAInspection (HTTPS
// inspection) or api.EgressCAEnvironment (the environment's own names). host.ErrAgentTooOld is an agent that has no egress-ca/1 (or egress-env-ca/1);
// ErrEgressUnsupported a machine whose trust store it can't write.
func (c *Client) SetEgressCA(ctx context.Context, kind string, cfg api.EgressCAConfig) (*api.EgressCAStatus, error) {
	var in api.EgressCAStatus
	if err := c.do(ctx, c.opts.CallTimeout*3, "PUT", api.EgressCAPath(kind), nil, cfg, &in); err != nil {
		return nil, egressCAErr(kind, err)
	}
	return &in, nil
}

// EgressCAStatus says which CA of the kind the machine has.
func (c *Client) EgressCAStatus(ctx context.Context, kind string) (*api.EgressCAStatus, error) {
	var in api.EgressCAStatus
	if err := c.do(ctx, c.opts.CallTimeout, "GET", api.EgressCAPath(kind), nil, nil, &in); err != nil {
		return nil, egressCAErr(kind, err)
	}
	return &in, nil
}

// RemoveEgressCA takes the CA of the kind out of the machine's trust store. It is not an error if there was none.
func (c *Client) RemoveEgressCA(ctx context.Context, kind string) error {
	return egressCAErr(kind, c.do(ctx, c.opts.CallTimeout*3, "DELETE", api.EgressCAPath(kind), nil, nil, nil))
}

func egressCAErr(kind string, err error) error {
	var re *RemoteError
	if errors.As(err, &re) {
		switch {
		case re.Status == http.StatusNotFound:
			cap := api.CapEgressCA
			if kind == api.EgressCAEnvironment {
				cap = api.CapEgressEnvCA
			}
			return fmt.Errorf("%w: the agent in the machine has no %s", ErrAgentTooOld, cap)
		case re.Code == api.CodeUnsupported:
			return fmt.Errorf("%w: %s", ErrEgressUnsupported, re.Message)
		}
	}
	return err
}
