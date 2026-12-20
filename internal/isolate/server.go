package isolate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"
)

// Request is one line a client sends: an operation and, for those that take one, a bridge.
type Request struct {
	Op     string `json:"op"` // ping, add, remove, check, list, transparent, features, ports, checkport, routed, stats, denied
	Bridge string `json:"bridge,omitempty"`
	// Transparent (op transparent) is the bridge's transparent way out; absent, the bridge has none.
	Transparent *Transparent `json:"transparent,omitempty"`
	// Ports (op ports) are the cards of the bridge whose ports are held to their own MAC and address, replacing the list it had; none
	// takes the bridge's ports away. Name (op checkport) is the port to wait for and check.
	Ports []Port `json:"ports,omitempty"`
	Name  string `json:"name,omitempty"`
	// Routed (op routed) is what the machines of the bridge may do to each other when the host routes between them; absent, the bridge has no
	// routed peers.
	Routed *Routed `json:"routed,omitempty"`
}

// Response is the one line that answers.
type Response struct {
	OK       bool      `json:"ok"`
	Error    string    `json:"error,omitempty"`
	Bridges  []string  `json:"bridges,omitempty"`
	Features *Features `json:"features,omitempty"`
	// Stats (op stats) are the counters of a routed bridge's rules.
	Stats *Stats `json:"stats,omitempty"`
	// Denied (op denied) is what a routed bridge listed as denied.
	Denied *Denied `json:"denied,omitempty"`
}

const maxBridges = 4096

// maxRequest is the longest line a client may send.
const maxRequest = 1 << 20

// NFT is the firewall as the server uses it: it applies a script and lists its table. The real one runs the nft program.
type NFT interface {
	Apply(ctx context.Context, script string) error
	// List returns `nft -j list table inet wei_isolate`, or an error for which errors.Is(err, ErrNoTable) holds.
	List(ctx context.Context) ([]byte, error)
	// Check asks the kernel whether it would take a script, and applies nothing (nft -c).
	Check(ctx context.Context, script string) error
	// ListPorts returns `nft -j list table netdev wei_ports`, or an error for which errors.Is(err, ErrNoTable) holds.
	ListPorts(ctx context.Context) ([]byte, error)
}

// ErrNoTable: the table is not in the firewall.
var ErrNoTable = errors.New("the table is not in the firewall")

// ExecNFT runs the program nft, found by absolute path (the unit's PATH is not trusted for something that runs with a
// capability).
type ExecNFT struct{ Path string }

func (e ExecNFT) path() (string, error) {
	if e.Path != "" {
		return e.Path, nil
	}
	for _, p := range []string{"/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft", "/bin/nft"} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("the nft program (package nftables) was not found")
}

// Apply implements NFT.
func (e ExecNFT) Apply(ctx context.Context, script string) error {
	return e.run(ctx, script, "-f", "-")
}

// Check implements NFT.
func (e ExecNFT) Check(ctx context.Context, script string) error {
	return e.run(ctx, script, "-c", "-f", "-")
}

func (e ExecNFT) run(ctx context.Context, script string, args ...string) error {
	p, err := e.path()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, p, args...)
	cmd.Stdin = stringsReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nft: %v: %s", err, trim(out))
	}
	return nil
}

// List implements NFT.
func (e ExecNFT) List(ctx context.Context) ([]byte, error) { return e.list(ctx, "inet", Table) }

// ListPorts implements NFT.
func (e ExecNFT) ListPorts(ctx context.Context) ([]byte, error) {
	return e.list(ctx, "netdev", PortsTable)
}

func (e ExecNFT) list(ctx context.Context, family, table string) ([]byte, error) {
	p, err := e.path()
	if err != nil {
		return nil, err
	}
	out, err := exec.CommandContext(ctx, p, "-j", "list", "table", family, table).CombinedOutput()
	if err != nil {
		// nft says "No such file or directory" for a table that is not there.
		if len(out) > 0 && (contains(out, "No such file") || contains(out, "does not exist")) {
			return nil, ErrNoTable
		}
		return nil, fmt.Errorf("nft: %v: %s", err, trim(out))
	}
	return out, nil
}

// Server holds the set of isolated bridges: in the firewall, and in a file, so that the table is made again at boot before
// anything else asks.
type Server struct {
	NFT      NFT
	StateDir string
	Log      *slog.Logger
	// Heal is how often the table is looked at and made again when something removed it (default 10 s; negative: never).
	Heal time.Duration

	// Links lists the interfaces that exist now, with their indexes (default: the system's), and Watch says when that may have changed (default: a netlink
	// subscription to link changes, with a slow poll as the net under it). The ports' chains are made for the interfaces that exist,
	// and again when one is made, which is a new device with the name of an old one that had a chain. Tests give both.
	Links func() map[string]int
	Watch func(ctx context.Context) <-chan struct{}
	// Switch makes the ports of a bridge a static switch (switch.go); nil: it does not. The program gives the netlink one.
	Switch Switch
	// Forwarding is the forwarding switch of a routed bridge (forwarding.go); nil: routed peers are refused. The program gives the proc one.
	Forwarding Forwarding
	// Conntrack cuts the tracked connections that new rules no longer let through (conntrack.go); nil: a restricted bridge and deny rules are
	// refused. The program gives the netlink one.
	Conntrack Conntrack
	// Tables says when the program's table may have been changed by another tool (default: a subscription to the firewall's events); the table is
	// looked at when it does. Nil: only the heal looks.
	Tables func(ctx context.Context) <-chan struct{}
	// PortWait is how long the check of a port waits for its interface to appear (default 5 s).
	PortWait time.Duration

	mu      sync.Mutex
	bridges []string
	tr      map[string]Transparent
	ports   map[string][]Port
	// routed is the bridges whose machines reach each other through the host, and forwarded the bridges whose forwarding switch this program
	// turned on (the ones it turns off again when they stop being routed).
	routed    map[string]Routed
	forwarded map[string]bool
	// cutOwed is the routed bridges whose tracked connections are to be looked at again (their rules changed, or the last try failed).
	cutOwed map[string]bool
	// applied is the interfaces (with their indexes) that the chains of the ports in the firewall were made for.
	applied     map[string]int
	appliedOnce bool
	// switched is the ports that the static switch holds an entry for.
	switched map[string]switchState
}

type stateFile struct {
	Bridges     []string               `json:"bridges"`
	Transparent map[string]Transparent `json:"transparent,omitempty"`
	Ports       map[string][]Port      `json:"ports,omitempty"`
	Routed      map[string]Routed      `json:"routed,omitempty"`
}

func (s *Server) statePath() string { return filepath.Join(s.StateDir, "bridges.json") }

func (s *Server) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

// Start reads the bridges kept from before and installs the table with them.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sf stateFile
	if b, err := os.ReadFile(s.statePath()); err == nil {
		if json.Unmarshal(b, &sf) != nil {
			s.logger().Warn("the list of bridges is damaged and was set aside", "file", s.statePath())
			_ = os.Rename(s.statePath(), s.statePath()+".damaged")
		}
		for _, n := range sf.Bridges {
			if ValidBridge(n) && !slices.Contains(s.bridges, n) && len(s.bridges) < maxBridges {
				s.bridges = append(s.bridges, n)
			}
		}
		for n, t := range sf.Transparent {
			if slices.Contains(s.bridges, n) && t.Validate() == nil {
				if s.tr == nil {
					s.tr = map[string]Transparent{}
				}
				s.tr[n] = t
			} else {
				s.logger().Warn("a transparent way out in the kept list is not valid or not for a kept bridge; left out", "bridge", n)
			}
		}
		for n, ps := range sf.Ports {
			if slices.Contains(s.bridges, n) && ValidatePorts(ps) == nil {
				if s.ports == nil {
					s.ports = map[string][]Port{}
				}
				s.ports[n] = ps
			} else {
				s.logger().Warn("the ports in the kept list are not valid or not for a kept bridge; left out", "bridge", n)
			}
		}
		for n, r := range sf.Routed {
			if slices.Contains(s.bridges, n) && s.Forwarding != nil && (s.Conntrack != nil || !r.Closed()) && r.Validate() == nil {
				if s.routed == nil {
					s.routed = map[string]Routed{}
				}
				s.routed[n] = r
			} else {
				s.logger().Warn("the routed peers in the kept list are not valid, not for a kept bridge or not possible here; left out", "bridge", n)
			}
		}
	}
	sort.Strings(s.bridges)
	if err := s.NFT.Apply(ctx, s.scriptFor(s.bridges, s.tr, s.routed, s.ports)); err != nil {
		return err
	}
	// The connections that were open when the program stopped may be ones that rules changed meanwhile no longer let through: looked at once.
	for b, r := range s.routed {
		if r.Closed() {
			s.markCutLocked(b)
		}
	}
	if err := s.reconcileForwardingLocked(ctx); err != nil {
		s.logger().Error("setting the forwarding of the routed networks failed", "error", err)
	}
	for b := range s.routed {
		s.cutLocked(ctx, b)
	}
	// The ports whose interfaces are there already (the program was restarted, the machines were not) get their chains at once; the others
	// when they come.
	if err := s.reconcilePortsLocked(ctx, true); err != nil {
		s.logger().Error("installing the chains of the ports failed", "error", err)
	}
	return nil
}

func (s *Server) script() string { return s.scriptFor(s.bridges, s.tr, s.routed, s.ports) }

// scriptFor is the table for the bridges and what they have: the transparent way out, and routed peers with the machines' addresses that the
// bridge's ports have.
func (s *Server) scriptFor(bridges []string, tr map[string]Transparent, routed map[string]Routed, ports map[string][]Port) string {
	return ScriptRouted(bridges, tr, plansOf(routed, ports))
}

func plansOf(routed map[string]Routed, ports map[string][]Port) map[string]RoutedPlan {
	if len(routed) == 0 {
		return nil
	}
	out := make(map[string]RoutedPlan, len(routed))
	for b, r := range routed {
		out[b] = planOf(r, ports[b])
	}
	return out
}

func (s *Server) persistLocked() error {
	if err := os.MkdirAll(s.StateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(stateFile{Bridges: s.bridges, Transparent: s.tr, Ports: s.ports, Routed: s.routed})
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath())
}

// Do carries out one request.
func (s *Server) Do(ctx context.Context, r Request) Response {
	if r.Op == "checkport" {
		return s.checkPort(ctx, r) // it waits, and takes the lock itself for each look
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func(err error) Response { return Response{Error: err.Error()} }
	switch r.Op {
	case "ping":
		return Response{OK: true}
	case "list":
		return Response{OK: true, Bridges: slices.Clone(s.bridges)}
	case "features":
		f := s.features(ctx)
		return Response{OK: true, Features: &f}
	case "add", "remove", "check", "transparent", "ports", "routed", "stats", "denied":
		if !ValidBridge(r.Bridge) {
			return fail(fmt.Errorf("%q is not the name of an isolated network", r.Bridge))
		}
	default:
		return fail(fmt.Errorf("unknown operation %q", r.Op))
	}
	has := slices.Contains(s.bridges, r.Bridge)
	switch r.Op {
	case "add":
		if !has {
			if len(s.bridges) >= maxBridges {
				return fail(errors.New("too many isolated networks"))
			}
			next := append(slices.Clone(s.bridges), r.Bridge)
			sort.Strings(next)
			if err := s.NFT.Apply(ctx, s.scriptFor(next, s.tr, s.routed, s.ports)); err != nil {
				return fail(err)
			}
			s.bridges = next
			if err := s.persistLocked(); err != nil {
				return fail(fmt.Errorf("the table is in force but the list could not be kept: %w", err))
			}
		}
		// In force: a check that it is, so that "added" means "enforced" even where the table was removed meanwhile. (The bridge's interface is made
		// after this call, so a bridge that has routed peers from before is not asked for its forwarding switch yet.)
		return s.checkLockedFor(ctx, r.Bridge, false)
	case "remove":
		if has {
			next := slices.DeleteFunc(slices.Clone(s.bridges), func(n string) bool { return n == r.Bridge })
			tr := maps.Clone(s.tr)
			delete(tr, r.Bridge)
			rt, ports := maps.Clone(s.routed), maps.Clone(s.ports)
			delete(rt, r.Bridge)
			delete(ports, r.Bridge)
			if err := s.NFT.Apply(ctx, s.scriptFor(next, tr, rt, ports)); err != nil {
				return fail(err)
			}
			s.bridges, s.tr = next, tr
			if _, had := s.routed[r.Bridge]; had {
				// The bridge's switch is its own interface's and goes with the interface (Incus removes the network after this call); nothing is
				// left to turn off, so the record only is let go.
				s.routed = rt
				delete(s.forwarded, r.Bridge)
			}
			if _, had := s.ports[r.Bridge]; had {
				s.ports = maps.Clone(s.ports)
				delete(s.ports, r.Bridge)
				if err := s.reconcilePortsLocked(ctx, true); err != nil {
					s.logger().Warn("taking the ports of a removed network out of the firewall failed", "bridge", r.Bridge, "error", err)
				}
			}
			if err := s.persistLocked(); err != nil {
				return fail(err)
			}
		}
		return Response{OK: true}
	case "ports":
		return s.doPorts(ctx, r)
	case "routed":
		return s.doRouted(ctx, r)
	case "stats":
		return s.doStats(ctx, r)
	case "denied":
		return s.doDenied(ctx, r)
	case "transparent":
		if !has {
			return fail(fmt.Errorf("%s is not an isolated network of the program's (add it first)", r.Bridge))
		}
		tr := maps.Clone(s.tr)
		if r.Transparent == nil {
			delete(tr, r.Bridge)
		} else {
			if err := r.Transparent.Validate(); err != nil {
				return fail(err)
			}
			if tr == nil {
				tr = map[string]Transparent{}
			}
			t := *r.Transparent
			t.Cards = slices.Clone(t.Cards)
			sort.Slice(t.Cards, func(i, j int) bool { return t.Cards[i].MAC < t.Cards[j].MAC })
			tr[r.Bridge] = t
		}
		if !maps.EqualFunc(tr, s.tr, transparentEqual) {
			if err := s.NFT.Apply(ctx, s.scriptFor(s.bridges, tr, s.routed, s.ports)); err != nil {
				return fail(err)
			}
			s.tr = tr
			if err := s.persistLocked(); err != nil {
				return fail(fmt.Errorf("the table is in force but the list could not be kept: %w", err))
			}
		}
		return s.checkLocked(ctx, r.Bridge)
	default: // check
		return s.checkLocked(ctx, r.Bridge)
	}
}

func transparentEqual(a, b Transparent) bool {
	return a.Gateway == b.Gateway && a.Port == b.Port && a.DNSPort == b.DNSPort && slices.Equal(a.Cards, b.Cards)
}

// features asks the kernel, for each part the transparent way out needs, whether it takes a script that uses it. A part that
// another needs is not asked once that is missing.
func (s *Server) features(ctx context.Context) Features {
	var f Features
	natMissing := false
	for _, p := range FeatureProbes {
		if p.Name == FeatRedirect && natMissing {
			continue // a redirect lives in a nat chain: there is nothing to say of it until that is there
		}
		if err := s.NFT.Check(ctx, p.Script); err != nil {
			f.Missing = append(f.Missing, p.Name+" ("+p.Why+")")
			if p.Name == FeatNAT {
				natMissing = true
			}
		}
	}
	// What filtered peers need is its own list: a kernel without it still isolates, and still has the transparent way out.
	for _, p := range PortProbes {
		if err := s.NFT.Check(ctx, p.Script); err != nil {
			f.PortsMissing = append(f.PortsMissing, p.Name+" ("+p.Why+")")
			if p.Name == FeatNetdevIngress {
				break // the rest is not asked of a kernel that has no such chain
			}
		}
	}
	// What routed peers need beyond that: the nftables of the kernel, and the right to write the bridge's forwarding switch. It is asked only of a
	// program that has the switch to write (the one of the unit; a test without one has no routed peers to give).
	if s.Forwarding == nil {
		f.RoutedMissing = append(f.RoutedMissing, FeatSysctl+" (this program was made without the forwarding switch of the bridge)")
		return f
	}
	for _, p := range RoutedProbes {
		if err := s.NFT.Check(ctx, p.Script); err != nil {
			f.RoutedMissing = append(f.RoutedMissing, p.Name+" ("+p.Why+")")
		}
	}
	if err := s.Forwarding.Writable(); err != nil {
		f.RoutedMissing = append(f.RoutedMissing, FeatSysctl+" (the forwarding switch of the network's bridge, so that the host routes between the machines: "+err.Error()+")")
	}
	// What the rules between the machines need beyond that.
	for _, p := range RulesProbes {
		if err := s.NFT.Check(ctx, p.Script); err != nil {
			f.RulesMissing = append(f.RulesMissing, p.Name+" ("+p.Why+")")
		}
	}
	switch {
	case s.Conntrack == nil:
		f.RulesMissing = append(f.RulesMissing, FeatConntrackNL+" (this program was made without a way to cut the tracked connections that a rule no longer lets through)")
	default:
		if err := s.Conntrack.Available(); err != nil {
			f.RulesMissing = append(f.RulesMissing, FeatConntrackNL+" (to cut the tracked connections that a rule no longer lets through: "+err.Error()+")")
		}
	}
	return f
}

func (s *Server) checkLocked(ctx context.Context, bridge string) Response {
	return s.checkLockedFor(ctx, bridge, true)
}

// checkLockedFor is checkLocked; forwarding says whether the bridge's interface is there to be asked for its forwarding switch (a bridge with
// routed peers has it on, or it is made so here: it is this program's own setting, and Incus writes the same file when it sets the network up).
func (s *Server) checkLockedFor(ctx context.Context, bridge string, forwarding bool) Response {
	j, err := s.NFT.List(ctx)
	if err == nil {
		err = s.enforcedLocked(j, bridge)
		if err == nil && forwarding {
			if _, ok := s.routed[bridge]; ok {
				err = s.ensureForwardingLocked(bridge)
			}
		}
	}
	if err != nil {
		return Response{Error: err.Error()}
	}
	return Response{OK: true}
}

// enforcedLocked says whether the listing of the table is what the table of a bridge should be (nil), or what is not.
func (s *Server) enforcedLocked(listing []byte, bridge string) error {
	var tr *Transparent
	if t, ok := s.tr[bridge]; ok {
		tr = &t
	}
	var rp *RoutedPlan
	if r, ok := s.routed[bridge]; ok {
		p := planOf(r, s.ports[bridge])
		rp = &p
	}
	return EnforcedRouted(listing, bridge, tr, rp)
}

// heal looks at the table and installs it again when it is gone or wrong: a firewall tool that reloads the whole rule set
// removes what it did not make. The order is the one that fails closed: a routed bridge whose table is not what it should be has its forwarding
// turned off first (the host routes between the machines of a bridge only where a table says what may go), the table is made again, and the
// forwarding is turned on again for the bridges whose table is right.
func (s *Server) heal(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reconcilePortsLocked(ctx, true); err != nil {
		s.logger().Warn("the table of ports was changed and could not be made again", "error", err)
	}
	s.healTableLocked(ctx)
	if err := s.reconcileForwardingLocked(ctx); err != nil {
		s.logger().Warn("the forwarding of a routed network was changed and could not be set again", "error", err)
	}
	for b := range s.cutOwed {
		s.cutLocked(ctx, b)
	}
}

// healTableLocked makes the table again when it is wrong, with the forwarding of the routed bridges off while it is.
func (s *Server) healTableLocked(ctx context.Context) {
	var broken []string
	problem := ""
	for _, n := range s.bridges {
		if r := s.checkLockedFor(ctx, n, false); !r.OK {
			broken, problem = append(broken, n), r.Error
		}
	}
	if len(broken) > 0 {
		for _, n := range broken {
			if err := s.forwardingOffLocked(n); err != nil {
				s.logger().Error("turning off the forwarding of a routed network whose table is wrong failed", "bridge", n, "error", err)
			}
		}
		s.logger().Warn("the table of isolated networks was changed; installing it again", "problem", problem)
		if err := s.NFT.Apply(ctx, s.script()); err != nil {
			s.logger().Error("installing the table failed", "error", err)
		}
		return
	}
	if len(s.bridges) == 0 {
		if _, err := s.NFT.List(ctx); errors.Is(err, ErrNoTable) {
			_ = s.NFT.Apply(ctx, Script(nil, nil))
		}
	}
}

// watchTables looks at the table whenever another tool may have changed it, so that a table that was deleted is made again in a moment and not
// when the heal next comes by (measured: the kernel tells within 4 ms; the gap with the table gone is otherwise up to the heal's interval).
func (s *Server) watchTables(ctx context.Context, ev <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ev:
			if !ok {
				return
			}
			// What a transaction of ours or of another tool makes is a burst of events: one look after it.
			select {
			case <-time.After(30 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			for drained := false; !drained; {
				select {
				case <-ev:
				default:
					drained = true
				}
			}
			s.mu.Lock()
			s.healTableLocked(ctx)
			err := s.reconcileForwardingLocked(ctx)
			s.mu.Unlock()
			if err != nil {
				s.logger().Warn("the forwarding of a routed network could not be set after a change of the firewall", "error", err)
			}
		}
	}
}

// Serve answers requests on ln until ctx ends. One request is a line of JSON and so is the answer; the connection then
// closes.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	go func() { <-ctx.Done(); _ = ln.Close() }()
	if every := s.Heal; every >= 0 {
		if every == 0 {
			every = 10 * time.Second
		}
		go func() {
			t := time.NewTicker(every)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					s.heal(ctx)
				}
			}
		}()
	}
	if s.Watch != nil {
		go s.watchPorts(ctx, s.Watch(ctx))
	}
	if s.Tables != nil {
		go s.watchTables(ctx, s.Tables(ctx))
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.serveConn(ctx, c)
	}
}

func (s *Server) serveConn(ctx context.Context, c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	// A request that lists the ports of a bridge is a few hundred bytes for each, and a bridge has up to MaxPorts of them.
	line, err := bufio.NewReaderSize(io.LimitReader(c, maxRequest), 64<<10).ReadBytes('\n')
	var req Request
	resp := Response{Error: "the request is not a line of JSON"}
	if (err == nil || errors.Is(err, io.EOF)) && json.Unmarshal(line, &req) == nil {
		resp = s.Do(ctx, req)
	}
	b, _ := json.Marshal(resp)
	_, _ = c.Write(append(b, '\n'))
}
