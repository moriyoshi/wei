package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// serveControl accepts the streams of a machine's control session until it ends. The destination of a stream is the guest's
// text and nothing else (AGENTS.md): it is a candidate for the policy and a string to resolve, and is checked again here with
// the function the agent used.
func (s *Service) serveControl(ctx context.Context, m *machine, sess *mux.Session) {
	for {
		st, _, err := sess.Accept(ctx)
		if err != nil {
			return
		}
		go s.handleStream(ctx, m, st)
	}
}

// reply answers the agent's opening of a stream.
func reply(st *mux.Stream, o api.EgressOpened) error {
	b, _ := json.Marshal(o)
	_, err := st.Write(append(b, '\n'))
	return err
}

// refuseReply says no. A reset would drop the answer if it arrived first (the stream's Close sends one), so the host finishes
// its side and waits a moment for the agent, which closes when it has read the answer.
func refuseReply(st *mux.Stream, code, why string) {
	if reply(st, api.EgressOpened{OK: false, Code: code, Reason: why}) == nil && st.CloseWrite() == nil {
		_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, st)
	}
	_ = st.Close()
}

// readOpen reads the one JSON line that starts a stream.
func readOpen(br *bufio.Reader) (api.EgressOpen, error) {
	var line []byte
	for {
		b, err := br.ReadByte()
		if err != nil {
			return api.EgressOpen{}, err
		}
		if b == '\n' {
			break
		}
		line = append(line, b)
		if len(line) > api.MaxEgressLine {
			return api.EgressOpen{}, errors.New("the opening line is too long")
		}
	}
	var o api.EgressOpen
	if err := json.Unmarshal(line, &o); err != nil {
		return api.EgressOpen{}, fmt.Errorf("the opening line is not understood: %v", err)
	}
	return o, nil
}

func (s *Service) handleStream(ctx context.Context, m *machine, st *mux.Stream) {
	defer func() { _ = st.Close() }()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(st, 16<<10)
	open, err := readOpen(br)
	if err != nil {
		refuseReply(st, api.EgressCodeBad, "the request could not be read: "+err.Error())
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	tgt, err := open.Check()
	if err != nil {
		m.add(&m.nBad)
		refuseReply(st, api.EgressCodeBad, "the destination is not valid: "+err.Error())
		return
	}
	adm, ref := s.admit(ctx, m, tgt, open.Program, open.Kind, "tcp", nil)
	if ref != nil {
		if !ref.gone {
			refuseReply(st, ref.code, ref.why)
		}
		return
	}
	defer adm.release()
	defer adm.conn.Close()
	if err := reply(st, api.EgressOpened{OK: true}); err != nil {
		return
	}
	s.relay(m, st, br, adm, tgt, open.Kind)
}

// relay carries an admitted connection and counts what happens (the restrictions that closed it, in the audit log).
func (s *Service) relay(m *machine, st guestConn, br *bufio.Reader, adm *admitted, tgt dest.Target, kind string) {
	m.applyRate() // the rate in force now: the configuration's and the spec's
	if err := relayConn(st, br, adm.conn, tgt, kind, adm.verdict.Allow, &m.bytes, s.inspectEnv(m)); err != nil {
		var re *restrictionError
		if errors.As(err, &re) {
			m.add(&m.nRestricted)
			s.audit.Aggregate(Entry{Kind: LogRestrict, Env: m.env, Machine: m.name, Destination: tgt.Host(), Port: tgt.Port, Proto: "tcp", Detail: re.msg})
		}
		_ = adm.conn.Close()
		_ = st.Close()
	}
}

// inspectEnv is what the inspection of this machine's connections uses.
func (s *Service) inspectEnv(m *machine) *inspectEnv {
	roots := s.o.UpstreamRoots
	if roots == nil {
		roots = seamRoots()
	}
	return &inspectEnv{
		leaf: func(ctx context.Context, name string) (*tls.Certificate, error) {
			return s.leafFor(ctx, m.env, m.name, name)
		},
		secrets:        s.secrets,
		roots:          roots,
		verifier:       func(ctx context.Context) (*certauth.Verifier, error) { return s.verifierOf(ctx, m.env) },
		upstreamFailed: func(host string, port int, err error) { s.noteUpstream(m.env, m.name, host, port, err) },
		clientCert:     func(name string) (*tls.Certificate, bool) { return s.clients.Lookup(m.env, name) },
		clientCertUsed: func(name, host string, port int) { s.clientCertUsed(m.env, m.name, name, host, port) },
	}
}

// refusal is a connection that is not let through: the code and the reason the machine is told (the proxy sends them to its
// agent; the transparent way out resets the connection and keeps them in the log). gone says that the machine gave up while it
// waited, and nobody needs telling.
type refusal struct {
	code, why string
	gone      bool
	// budget: the refusal is the budget of the names that no rule covers (dnsbudget.go), whose why a machine's resolver is told
	budget bool
}

// admitted is a connection that may go on: the connection to its destination, the verdict (the rules that cover it, for the
// restrictions on what it carries), and what to call when it is over.
type admitted struct {
	conn    net.Conn
	verdict Verdict
	release func()
}

// judge is the rules of a query, and the question to a person when no rule covers it (the caller waits for the answer, up to the
// hold time, and the question is put again when the rules changed meanwhile). It returns the verdict of an allowed query, or the
// refusal; what refuses is counted and logged here.
func (s *Service) judge(ctx context.Context, m *machine, q Query, prog *api.EgressProgram, kind string, peek func() string) (Verdict, *refusal) {
	tgt := q.Target
	proto := q.Proto
	if q.Lookup {
		proto = "dns"
	}
	var verdict Verdict
	claimed, peeked := "", false
	for attempt := 0; ; attempt++ {
		if attempt > 0 { // the rules changed while it waited: so may have what the query is made of
			fresh := s.query(m, tgt)
			fresh.Proto, fresh.Lookup = q.Proto, q.Lookup
			q = fresh
		}
		q.Claimed = claimed
		verdict = s.policy.Evaluate(q)
		if verdict.Outcome != Asked {
			break
		}
		if q.Lookup && s.cfg().DNSGate == GateConnect {
			// egress.dns.gate: connect. A name that nothing decides is looked up without a question (the rate of lookups is
			// limited, and a deny rule or a name that is never reachable has been judged above and below); the question comes
			// with the connection to what it answered.
			if why := s.unmatchedOver(m, tgt.Name); why != "" {
				// The names no rule covers have a budget a minute (dnsbudget.go): a stream of distinct, long ones is a way out for data.
				m.add(&m.nLimit)
				s.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Proto: "dns", Detail: "too many names that no rule covers: " + why})
				return verdict, &refusal{code: api.EgressCodeLimit, why: why, budget: true}
			}
			break
		}
		if attempt >= 3 {
			return verdict, &refusal{code: api.EgressCodeDenied, why: "the rules changed too often while this connection waited"}
		}
		if peek != nil && !peeked && tgt.IsAddr() && len(q.Names) == 0 {
			peeked = true
			// A bare address that no lookup names, about to be put to a person: what the machine's first bytes say it is for makes
			// the question readable. Read before asking, once; it changes nothing about what the answer binds to.
			claimed = peek()
			q.Claimed = claimed
		}
		res, why := s.pending.Ask(ctx, q, prog, kind)
		switch res {
		case ResolvedGone:
			return verdict, &refusal{gone: true}
		case ResolvedTimeout:
			m.add(&m.nDenied)
			return verdict, &refusal{code: api.EgressCodeTimeout, why: why}
		case ResolvedLimit:
			m.add(&m.nLimit)
			return verdict, &refusal{code: api.EgressCodeLimit, why: why}
		case ResolvedMuted:
			m.add(&m.nDenied)
			return verdict, &refusal{code: api.EgressCodeDenied, why: why}
		}
	}
	switch verdict.Outcome {
	case Refused:
		m.add(&m.nRefused)
		s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Destination: tgt.Host(), Port: tgt.Port, Proto: proto, Detail: verdict.Reason})
		return verdict, &refusal{code: api.EgressCodeRefused, why: verdict.Reason}
	case Denied:
		m.add(&m.nDenied)
		ruleID := ""
		if verdict.Rule != nil {
			ruleID = verdict.Rule.ID
		}
		s.audit.Aggregate(Entry{Kind: LogDeny, Env: m.env, Machine: m.name, Destination: tgt.Host(), Port: tgt.Port, Proto: proto, Detail: verdict.Reason, Rule: ruleID})
		return verdict, &refusal{code: api.EgressCodeDenied, why: verdict.Reason}
	}
	return verdict, nil
}

// admit is the policy of a connection of a machine, the same for the proxy and the transparent way out: the safety caps, the rules
// and the question to a person (the connection waits for the answer, up to the hold time), and then the dial. prog is the program
// as the machine reports it (nil when it can't).
func (s *Service) admit(ctx context.Context, m *machine, tgt dest.Target, prog *api.EgressProgram, kind, proto string, peek func() string) (*admitted, *refusal) {
	// The safety caps: connections of this machine, and of all.
	if !s.acquire(m) {
		m.add(&m.nLimit)
		s.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Destination: tgt.Host(), Port: tgt.Port, Detail: "too many connections at once"})
		return nil, &refusal{code: api.EgressCodeLimit, why: fmt.Sprintf("this machine already has %d connections through the host; wait for some to end", connMax(m.name, s.cfg().Limits))}
	}
	ok := false
	defer func() {
		if !ok {
			s.release(m)
		}
	}()

	q := s.query(m, tgt)
	q.Proto = proto
	verdict, ref := s.judge(ctx, m, q, prog, kind, peek)
	if ref != nil {
		return nil, ref
	}
	// A connection that a rule inspects is not carried while the machine can't trust the host's certificate.
	if ref := s.inspectGate(ctx, m, verdict, tgt); ref != nil {
		s.audit.Aggregate(Entry{Kind: LogRestrict, Env: m.env, Machine: m.name, Destination: tgt.Host(), Port: tgt.Port, Proto: proto, Detail: ref.why})
		return nil, ref
	}

	conn, answers, err := s.dialer.Dial(ctx, tgt)
	if err != nil {
		var de *DialError
		code, why := api.EgressCodeUnreachable, err.Error()
		if errors.As(err, &de) {
			code, why = de.Code, de.Reason
		}
		if code == api.EgressCodeRefused {
			m.add(&m.nRefused)
			s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Destination: tgt.Host(), Port: tgt.Port, Proto: proto, Detail: why})
		} else {
			m.add(&m.nFailed)
		}
		return nil, &refusal{code: code, why: why}
	}
	if !tgt.IsAddr() {
		s.names.Record(m.env, m.name, tgt.Name, answers)
	}
	for _, r := range verdict.Allow {
		s.policy.Hit(r.ID)
	}
	m.add(&m.nAllowed)
	ok = true
	return &admitted{conn: conn, verdict: verdict, release: func() { s.release(m) }}, nil
}

// query makes the question for a connection of a machine: what is known of the destination, and of the machine now.
func (s *Service) query(m *machine, tgt dest.Target) Query {
	m.mu.Lock()
	via := m.info.Via
	m.mu.Unlock()
	q := Query{Env: m.env, Machine: m.name, Target: tgt, Proto: "tcp", Ask: m.ask(), Provisioning: s.isProvisioning(m.env, m.name), Via: via}
	if tgt.IsAddr() {
		q.Names = s.names.NamesFor(m.env, m.name, tgt.Addr)
	}
	return q
}

var (
	_ = io.EOF
	_ netip.Addr
	_ = strings.TrimSpace
)
