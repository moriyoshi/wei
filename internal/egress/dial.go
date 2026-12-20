package egress

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// DialError is a connection that could not be made, with the code the guest is told.
type DialError struct {
	Code   string // api.EgressCodeRefused or api.EgressCodeUnreachable
	Reason string
}

func (e *DialError) Error() string { return e.Reason }

// Dialer opens every outgoing connection of the feature. It never uses the system's proxy settings; it resolves a name with the
// host's resolver, drops every answer that is never reachable, and checks the address of each attempt again at the moment of
// connecting, so that an answer that changed, or an address that Happy Eyeballs chose, can't slip by.
type Dialer struct {
	Refuser *Refuser
	// Timeout is the whole connect (default 15 s); each address gets at most a third of it.
	Timeout time.Duration

	// Resolve and Connect are the seam of the tests: they replace the resolver and the connect, and are called only after the
	// refusal check of the address they are given. No configuration reaches them; in the shipped daemon they are nil.
	Resolve func(ctx context.Context, name string) ([]netip.Addr, error)
	Connect func(ctx context.Context, to netip.AddrPort) (net.Conn, error)
}

// maxAddrs bounds how many addresses of a name are tried.
const maxAddrs = 4

// Dial connects to a target. It returns the connection and the answers that were kept for a name.
func (d *Dialer) Dial(ctx context.Context, t dest.Target) (net.Conn, []netip.Addr, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var addrs []netip.Addr
	if t.IsAddr() {
		if why := d.Refuser.Check(t.Addr); why != "" {
			return nil, nil, &DialError{api.EgressCodeRefused, t.Host() + " is " + why}
		}
		addrs = []netip.Addr{t.Addr.Unmap()}
	} else {
		if why := CheckName(t.Name); why != "" {
			return nil, nil, &DialError{api.EgressCodeRefused, t.Name + " is " + why}
		}
		all, err := d.resolve(ctx, t.Name)
		if err != nil {
			return nil, nil, &DialError{api.EgressCodeUnreachable, fmt.Sprintf("the host could not find %s: %v", t.Name, simplify(err))}
		}
		dropped := ""
		for _, a := range all {
			a = a.Unmap()
			if why := d.Refuser.Check(a); why != "" {
				dropped = a.String() + " is " + why
				continue
			}
			if !slices.Contains(addrs, a) {
				addrs = append(addrs, a)
			}
		}
		if len(addrs) == 0 {
			if dropped != "" {
				return nil, nil, &DialError{api.EgressCodeRefused, t.Name + " resolves to an address that is never reachable (" + dropped + ")"}
			}
			return nil, nil, &DialError{api.EgressCodeUnreachable, "the host found no address for " + t.Name}
		}
		if len(addrs) > maxAddrs {
			addrs = addrs[:maxAddrs]
		}
	}
	var last error
	for _, a := range addrs {
		per, c := context.WithTimeout(ctx, max(timeout/3, time.Second))
		conn, err := d.connect(per, netip.AddrPortFrom(a, uint16(t.Port)))
		c()
		if err == nil {
			return conn, addrs, nil
		}
		last = err
		var de *DialError
		if errors.As(err, &de) && de.Code == api.EgressCodeRefused {
			return nil, nil, err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, nil, &DialError{api.EgressCodeUnreachable, fmt.Sprintf("the host could not connect to %s: %v", t, simplify(last))}
}

func (d *Dialer) resolve(ctx context.Context, name string) ([]netip.Addr, error) {
	if d.Resolve != nil {
		return d.Resolve(ctx, name)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
}

func (d *Dialer) connect(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
	if d.Connect != nil {
		// The test seam: the address was checked above (names) or at the top (addresses); check it here as well, so that the
		// seam can't be reached with an address that is refused.
		if why := d.Refuser.Check(to.Addr()); why != "" {
			return nil, &DialError{api.EgressCodeRefused, to.Addr().String() + " is " + why}
		}
		return d.Connect(ctx, to)
	}
	nd := net.Dialer{
		// Nothing of the host's proxy settings is used: this is a direct connection. The control runs at the moment of
		// connecting, on the address that is really being connected to.
		Control: func(network, address string, c syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return errors.New("the connect address is not understood")
			}
			if why := d.Refuser.Check(ap.Addr()); why != "" {
				return &DialError{api.EgressCodeRefused, ap.Addr().String() + " is " + why}
			}
			return nil
		},
	}
	network := "tcp4"
	if to.Addr().Is6() {
		network = "tcp6"
	}
	return nd.DialContext(ctx, network, to.String())
}

// simplify shortens a network error for a person.
func simplify(err error) string {
	if err == nil {
		return "unknown error"
	}
	var ne *net.OpError
	if errors.As(err, &ne) && ne.Err != nil {
		return ne.Err.Error()
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		if de.IsNotFound {
			return "no such name"
		}
		return de.Err
	}
	return err.Error()
}

// NewFetchDialer is the dialer of the daemon's other downloads (the plugin packages it fetches for a person): the same refusal check as the egress
// proxy has, with no rule that widens it. extraOwn lists more of the host's own ranges. In the build for end-to-end tests the seam applies, as for the
// proxy; in a shipped daemon it is not there.
func NewFetchDialer(extraOwn func() []netip.Prefix) *Dialer {
	d := &Dialer{Refuser: NewRefuser(extraOwn)}
	applySeam(d, nil)
	return d
}

// SeamRoots are the certificate authorities that a download of the daemon is verified against: nil (the system's) in a shipped daemon; in the build for
// end-to-end tests, the roots of the scenario's origins and only those.
func SeamRoots() *x509.CertPool { return seamRoots() }
