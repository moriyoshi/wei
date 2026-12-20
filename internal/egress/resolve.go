package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The questions of a machine's resolver for the host (api/resolver_stream.go, .agents/docs/design/agent-resolver.md, phase 2). The machine's agent
// opens one stream of the resolver's control session for every question about a name outside the zone; this is the host's end. The question is the
// guest's text and nothing else: the host never parses a DNS message of a guest, it parses one line of known fields, and checks the name again
// as it checks every name (AGENTS.md: guests are untrusted). The question carries no machine: it is the machine of the session that the daemon
// opened, never one that the guest names.
//
// A name is judged exactly as the transparent way out's own DNS judges it (dns.go): the same rules, the same dns.gate, the same question to a
// person, the same refusal of an address that is never reachable, the same ring of lookups. The two share lookupWhy.

const (
	// resolverReadWait is how long a stream may take to send its line.
	resolverReadWait = 10 * time.Second
	// resolverBadMax: a session that sends this many lines that can't be read is closed (the agent attaches again; a hostile one gains nothing).
	resolverBadMax = 100
)

// ResolverAttacher is what the resolver loop needs, besides ResolverHost, to open the control session of a machine (a Host that has none gives the
// machines no outward names: their agents answer SERVFAIL).
type ResolverAttacher interface {
	// ResolverAttach opens the control session of a running machine's resolver (the host's end). host.ErrAgentTooOld and host.ErrResolverUnsupported
	// are the answers of a machine that can't.
	ResolverAttach(ctx context.Context, env, machine string) (*mux.Session, error)
}

// ServeResolver accepts the streams of a machine's resolver session until it ends. env and machine are what the daemon dialled: the only identity
// a question has. A test of the service calls it with one end of a pipe.
func (s *Service) ServeResolver(ctx context.Context, env, machine string, sess *mux.Session) {
	var bad atomic.Int32
	for {
		st, target, err := sess.Accept(ctx)
		if err != nil {
			return
		}
		if target != api.ResolverTargetDNS {
			_ = st.Close()
			if bad.Add(1) >= resolverBadMax {
				_ = sess.Close()
				return
			}
			continue
		}
		go func() {
			if !s.handleResolverStream(ctx, env, machine, st) && bad.Add(1) >= resolverBadMax {
				s.audit.Note(Entry{Kind: LogLimit, Env: env, Machine: machine, Proto: "dns", Detail: "the machine's resolver sent too many lines that can't be read; its session is closed"})
				_ = sess.Close()
			}
		}()
	}
}

// answerLine writes the host's line and ends the stream. A reset would drop the line if it arrived before the agent had read it (the stream's Close
// sends one unless both fins have been seen), so the host finishes its side and waits for the agent's fin, which is already on its way: the agent sent
// it with its question. A guest that never finishes gets five seconds, and a stream that is not its own for longer.
func answerLine(st *mux.Stream, a api.ResolverAnswer) {
	b, _ := json.Marshal(a)
	if len(b) > api.MaxResolverAnswerLine {
		b, _ = json.Marshal(api.ResolverAnswer{RCode: api.ResolverRCodeServFail, EDE: api.ResolverEDEOther, Why: "wei: the answer was too long"})
	}
	_ = st.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := st.Write(append(b, '\n')); err == nil && st.CloseWrite() == nil {
		_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, st)
	}
	_ = st.Close()
}

// handleResolverStream is one question. It says whether the line was one the host could read.
func (s *Service) handleResolverStream(ctx context.Context, env, machine string, st *mux.Stream) (readable bool) {
	m := s.machineOf(env, machine)
	_ = st.SetReadDeadline(time.Now().Add(resolverReadWait))
	br := bufio.NewReaderSize(st, 1280)
	line, err := api.ReadLine(br, api.MaxResolverQuestionLine)
	if err != nil {
		if m != nil {
			m.add(&m.nBad)
		}
		answerLine(st, api.ResolverAnswer{RCode: api.ResolverRCodeRefused, EDE: api.ResolverEDEProhibited, Why: "wei: the question could not be read: " + cleanASCII(err.Error(), 80)})
		return false
	}
	_ = st.SetReadDeadline(time.Time{})
	q, err := api.ParseResolverQuestion(line)
	if err != nil {
		if m != nil {
			m.add(&m.nBad)
		}
		answerLine(st, api.ResolverAnswer{RCode: api.ResolverRCodeRefused, EDE: api.ResolverEDEProhibited, Why: "wei: " + cleanASCII(err.Error(), 120)})
		return false
	}
	if m == nil {
		// The resolver loop can attach before the service has looked at the machines (the two look at the engine on their own, the service every few
		// seconds): it is told to look now, and a moment of waiting is better than an error for the first name a machine asks.
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
	for i := 0; m == nil && i < 60 && ctx.Err() == nil; i++ {
		time.Sleep(50 * time.Millisecond)
		m = s.machineOf(env, machine)
	}
	if m == nil {
		answerLine(st, api.ResolverAnswer{RCode: api.ResolverRCodeServFail, EDE: api.ResolverEDENetwork, Why: "wei: this machine is not known to the host"})
		return true
	}
	// The lookup ends when the agent gives up (resets the stream); the question to a person stays until its hold time, as a connection's does, and its decision answers the next lookup.
	qctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-st.Done():
			cancel()
		case <-qctx.Done():
		}
	}()
	answerLine(st, s.resolveQuestion(qctx, m, q))
	return true
}

// machineOf is the machine the service keeps for an environment and a name, or nil.
func (s *Service) machineOf(env, name string) *machine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.machines[mkey(env, name)]
}

// ResolveFor answers a question as the host answers the machine's agent: the same function the control session's streams call. It is for tests of
// the judgement (and nothing else calls it): a machine the service does not know gets SERVFAIL.
func (s *Service) ResolveFor(ctx context.Context, env, machine string, q api.ResolverQuestion) api.ResolverAnswer {
	if err := q.Check(); err != nil {
		return checkAnswer(err)
	}
	m := s.machineOf(env, machine)
	if m == nil {
		return api.ResolverAnswer{RCode: api.ResolverRCodeServFail, EDE: api.ResolverEDENetwork, Why: "wei: this machine is not known to the host"}
	}
	return s.resolveQuestion(ctx, m, q)
}

// checkAnswer is the answer to a question whose field is wrong: a name that is not one that is looked up is NXDOMAIN, as at the transparent way out;
// the other fields name themselves and are refused.
func checkAnswer(err error) api.ResolverAnswer {
	if fe, ok := err.(*api.FieldError); ok && fe.Field == "name" {
		return api.ResolverAnswer{RCode: api.ResolverRCodeNXDomain}
	}
	return api.ResolverAnswer{RCode: api.ResolverRCodeRefused, EDE: api.ResolverEDEProhibited, Why: "wei: " + cleanASCII(err.Error(), 120)}
}

// resolveQuestion is the policy of one question: the order of the checks is the order at the transparent way out (dns.go: answer), with the
// limits first. The question was read by ParseResolverQuestion and is checked again here (it is the guest's).
func (s *Service) resolveQuestion(ctx context.Context, m *machine, q api.ResolverQuestion) api.ResolverAnswer {
	if err := q.Check(); err != nil {
		m.add(&m.nBad)
		return checkAnswer(err)
	}
	if q.Dropped > 0 {
		// The agent's own bucket dropped questions before this one: the flood it absorbed is still seen.
		s.audit.aggregateN(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Proto: "dns", Detail: "the machine's resolver dropped questions that went over its own limit"}, q.Dropped)
	}
	if !m.allowLookup(s.now()) {
		s.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Proto: "dns", Detail: "too many lookups a second"})
		m.add(&m.nLimit)
		return api.ResolverAnswer{RCode: api.ResolverRCodeRefused, Drop: true}
	}
	qtype := dnsmessage.Type(q.Type)
	switch qtype {
	case dnsmessage.TypeA, dnsmessage.TypeAAAA, dnsmessage.TypeCNAME, dnsmessage.TypeHTTPS, dnsmessage.TypeSVCB:
	default:
		// A name is a way out for a few bytes, and nothing here carries TXT or NULL to anyone (R3): refused, and seen.
		m.add(&m.nRefused)
		s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Destination: q.Name, Proto: "dns", Detail: "query type " + typeName(qtype) + " is not carried"})
		return api.ResolverAnswer{RCode: api.ResolverRCodeRefused, EDE: api.ResolverEDEProhibited, Why: "wei: query type " + typeName(qtype) + " is not carried"}
	}
	if why := s.noWayOut(m); why != "" {
		m.add(&m.nRefused)
		s.audit.Aggregate(Entry{Kind: LogRefuse, Env: m.env, Machine: m.name, Destination: q.Name, Proto: "dns", Detail: "no way out: " + why})
		return api.ResolverAnswer{RCode: api.ResolverRCodeNXDomain, EDE: api.ResolverEDEBlocked, Why: "wei: this machine has no way out (" + why + ")"}
	}
	if strings.Count(q.Name, ".") < 1 || len(q.Name) > dest.MaxNameLen {
		// A name of one label would be looked up by the host with its own search domains, which mean nothing to the machine.
		return api.ResolverAnswer{RCode: api.ResolverRCodeNXDomain}
	}
	if !m.takeLookup() {
		m.add(&m.nLimit)
		s.audit.Aggregate(Entry{Kind: LogLimit, Env: m.env, Machine: m.name, Destination: q.Name, Proto: "dns", Detail: "too many lookups wait at once"})
		return api.ResolverAnswer{RCode: api.ResolverRCodeRefused, EDE: api.ResolverEDEProhibited, Why: "wei: too many lookups wait at once"}
	}
	defer m.doneLookup()
	r := s.lookupWhy(ctx, m, q.Name, qtype)
	out := api.ResolverAnswer{RCode: int(r.rc), EDE: r.ede, Why: cleanASCII(r.why, api.MaxResolverEDEText)}
	for _, a := range r.addrs {
		if len(out.Addrs) == api.MaxResolverAnswer {
			break
		}
		out.Addrs = append(out.Addrs, a.String())
	}
	switch r.rc {
	case dnsmessage.RCodeSuccess, dnsmessage.RCodeNameError, dnsmessage.RCodeRefused:
	default:
		out.RCode = api.ResolverRCodeServFail
	}
	return out
}

// noWayOut says why a machine's lookups are never carried out, or "" when it has a way out: it has none (`via none`), or the egress feature is off.
func (s *Service) noWayOut(m *machine) string {
	m.mu.Lock()
	via := m.info.Via
	m.mu.Unlock()
	switch {
	case via == provapi.EgressProxy || via == provapi.EgressTransparent:
		if !s.cfg().Enabled {
			return "egress is turned off"
		}
		return ""
	default:
		return "isolation via none"
	}
}

func typeName(t dnsmessage.Type) string {
	n := strings.TrimPrefix(t.String(), "Type")
	if n == "" {
		return fmt.Sprint(uint16(t))
	}
	return n
}

// cleanASCII keeps printable ASCII and cuts the text: what a guest is told is the host's own words, and never carries a control character.
func cleanASCII(s string, max int) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < max; i++ {
		if c := s[i]; c >= 0x20 && c <= 0x7e {
			b.WriteByte(c)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

var _ netip.Addr
