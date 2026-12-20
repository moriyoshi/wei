package guest

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The resolver's DNS code is tested against golang.org/x/net/dns/dnsmessage, an encoder and decoder that the agent's code does not use: a
// message that this parser reads the way the test says is a message that a real library reads.

const testZone = "lab.wei.internal"

func testConfig(mode string) api.ResolverConfig {
	c := api.ResolverConfig{Listen: "127.0.0.57", Mode: mode, Zone: testZone, Generation: 7,
		Records: []api.ResolverRecord{
			{Name: "web." + testZone, Subtree: true, Addrs: []string{"10.99.1.2"}, TTL: 5},
			{Name: "db." + testZone, Subtree: true, Addrs: []string{"10.99.1.3", "fd00::3"}},
			{Name: "api." + testZone, Addrs: []string{"10.99.1.2"}},
			{Name: "many." + testZone, Addrs: []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"}},
		}}
	if mode == api.ResolverModeAll {
		c.Outward = api.ResolverOutwardNone
	}
	return c
}

func testEngine(t *testing.T, c api.ResolverConfig) *dnsEngine {
	t.Helper()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	e := newDNSEngine(nil)
	e.table.Store(newResTable(c, map[string][]netip.Addr{"wei-probe." + c.Zone: {netip.MustParseAddr(c.Listen)}}))
	return e
}

type qopts struct {
	rd      bool
	opt     bool
	optSize uint16
	optVer  uint8
	class   dnsmessage.Class
	opcode  int
	rawName string // used as it is when set
	id      uint16
}

func query(t *testing.T, name string, typ dnsmessage.Type, o qopts) []byte {
	t.Helper()
	if o.class == 0 {
		o.class = dnsmessage.ClassINET
	}
	if o.id == 0 {
		o.id = 0x4321
	}
	n, err := dnsmessage.NewName(name + ".")
	if o.rawName == "" && err != nil {
		t.Fatal(err)
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: o.id, RecursionDesired: o.rd, OpCode: dnsmessage.OpCode(o.opcode)})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: n, Type: typ, Class: o.class}); err != nil {
		t.Fatal(err)
	}
	if o.opt {
		if err := b.StartAdditionals(); err != nil {
			t.Fatal(err)
		}
		var h dnsmessage.ResourceHeader
		if err := h.SetEDNS0(int(o.optSize), dnsmessage.RCode(0), false); err != nil {
			t.Fatal(err)
		}
		h.TTL |= uint32(o.optVer) << 16
		if err := b.OPTResource(h, dnsmessage.OPTResource{}); err != nil {
			t.Fatal(err)
		}
	}
	msg, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if o.rawName != "" {
		// replace the name by hand-made bytes
		end := 12
		for msg[end] != 0 {
			end += int(msg[end]) + 1
		}
		end++
		msg = append(append(append([]byte{}, msg[:12]...), []byte(o.rawName)...), msg[end:]...)
	}
	return msg
}

type answer struct {
	h       dnsmessage.Header
	q       dnsmessage.Question
	answers []dnsmessage.Resource
	auth    []dnsmessage.Resource
	opt     *dnsmessage.Resource
	raw     []byte
	extRC   int
	ede     string
}

func parse(t *testing.T, msg []byte) answer {
	t.Helper()
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil {
		t.Fatalf("the answer does not parse: %v\n% x", err, msg)
	}
	a := answer{h: h, raw: msg}
	qs, err := p.AllQuestions()
	if err != nil {
		t.Fatalf("questions: %v", err)
	}
	if len(qs) == 1 {
		a.q = qs[0]
	}
	if a.answers, err = p.AllAnswers(); err != nil {
		t.Fatalf("answers: %v", err)
	}
	if a.auth, err = p.AllAuthorities(); err != nil {
		t.Fatalf("authorities: %v", err)
	}
	adds, err := p.AllAdditionals()
	if err != nil {
		t.Fatalf("additionals: %v", err)
	}
	for i := range adds {
		if adds[i].Header.Type == dnsmessage.TypeOPT {
			a.opt = &adds[i]
			a.extRC = int(adds[i].Header.TTL >> 24)
			if o, ok := adds[i].Body.(*dnsmessage.OPTResource); ok {
				for _, op := range o.Options {
					if op.Code == 15 && len(op.Data) >= 2 {
						a.ede = string(op.Data[2:])
					}
				}
			}
		}
	}
	return a
}

func ask(t *testing.T, e *dnsEngine, name string, typ dnsmessage.Type, o qopts) answer {
	t.Helper()
	out, limited := e.answer(query(t, name, typ, o), false)
	if out == nil {
		t.Fatalf("no answer to %s %v (limited %v)", name, typ, limited)
	}
	return parse(t, out)
}

func addrsOf(a answer) []string {
	var out []string
	for _, r := range a.answers {
		switch b := r.Body.(type) {
		case *dnsmessage.AResource:
			out = append(out, netip.AddrFrom4(b.A).String())
		case *dnsmessage.AAAAResource:
			out = append(out, netip.AddrFrom16(b.AAAA).String())
		}
	}
	return out
}

func TestTheZoneIsAnsweredFromTheRecords(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	cases := []struct {
		name  string
		typ   dnsmessage.Type
		rcode dnsmessage.RCode
		want  []string
	}{
		{"web." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"10.99.1.2"}},
		{"WEB." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"10.99.1.2"}},
		{"x.y.web." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"10.99.1.2"}}, // a machine owns its subdomains
		{"db." + testZone, dnsmessage.TypeAAAA, dnsmessage.RCodeSuccess, []string{"fd00::3"}},
		{"db." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"10.99.1.3"}},
		{"web." + testZone, dnsmessage.TypeAAAA, dnsmessage.RCodeSuccess, nil}, // an IPv4-only record: no data, not NXDOMAIN
		{"api." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"10.99.1.2"}},
		{"sub.api." + testZone, dnsmessage.TypeA, dnsmessage.RCodeNameError, nil}, // an alias is exact
		{"nothere." + testZone, dnsmessage.TypeA, dnsmessage.RCodeNameError, nil},
		{testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, nil}, // the apex exists and has no address
		{"many." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"}},
		{"wei-probe." + testZone, dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"127.0.0.57"}},
		{"web.other.wei.internal", dnsmessage.TypeA, dnsmessage.RCodeNameError, nil}, // another environment's zone: it does not exist here
		{"wei.internal", dnsmessage.TypeA, dnsmessage.RCodeNameError, nil},
		{"localhost", dnsmessage.TypeA, dnsmessage.RCodeSuccess, []string{"127.0.0.1"}},
		{"a.b.localhost", dnsmessage.TypeAAAA, dnsmessage.RCodeSuccess, []string{"::1"}},
	}
	for _, c := range cases {
		a := ask(t, e, c.name, c.typ, qopts{rd: true})
		if a.h.RCode != c.rcode || strings.Join(addrsOf(a), ",") != strings.Join(c.want, ",") {
			t.Errorf("%s %v: rcode %v answers %v, want %v %v", c.name, c.typ, a.h.RCode, addrsOf(a), c.rcode, c.want)
		}
		if !a.h.Response || !a.h.RecursionAvailable || !a.h.RecursionDesired || a.h.ID != 0x4321 {
			t.Errorf("%s: header %+v", c.name, a.h)
		}
		if strings.HasSuffix(c.name, testZone) && !a.h.Authoritative {
			t.Errorf("%s: a zone answer is authoritative", c.name)
		}
	}
	if a := ask(t, e, "web."+testZone, dnsmessage.TypeA, qopts{}); a.answers[0].Header.TTL != 5 {
		t.Errorf("ttl %d", a.answers[0].Header.TTL)
	}
	if a := ask(t, e, "api."+testZone, dnsmessage.TypeA, qopts{}); a.answers[0].Header.TTL != api.ResolverTTL {
		t.Errorf("the default ttl is %d, got %d", api.ResolverTTL, a.answers[0].Header.TTL)
	}
}

func TestANegativeAnswerCarriesTheZonesSOAWhoseSerialIsTheGeneration(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	a := ask(t, e, "nothere."+testZone, dnsmessage.TypeA, qopts{})
	if len(a.auth) != 1 {
		t.Fatalf("authority: %v", a.auth)
	}
	soa, ok := a.auth[0].Body.(*dnsmessage.SOAResource)
	if !ok || soa.Serial != 7 || soa.MinTTL != 5 || a.auth[0].Header.TTL != 5 || a.auth[0].Header.Name.String() != testZone+"." {
		t.Fatalf("%+v %+v", a.auth[0].Header, a.auth[0].Body)
	}
	// SOA of the apex is an answer, for `dig SOA`.
	a = ask(t, e, testZone, dnsmessage.TypeSOA, qopts{})
	if len(a.answers) != 1 || a.answers[0].Body.(*dnsmessage.SOAResource).Serial != 7 {
		t.Fatalf("%v", a.answers)
	}
	// NODATA keeps the SOA too.
	a = ask(t, e, "web."+testZone, dnsmessage.TypeAAAA, qopts{})
	if len(a.auth) != 1 || a.h.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("%v %v", a.h, a.auth)
	}
}

func TestTypesOfTheZone(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	for _, typ := range []dnsmessage.Type{dnsmessage.TypeCNAME, dnsmessage.TypeHTTPS, dnsmessage.TypeSVCB, dnsmessage.TypeSRV, dnsmessage.TypeTXT} {
		a := ask(t, e, "web."+testZone, typ, qopts{})
		if a.h.RCode != dnsmessage.RCodeSuccess || len(a.answers) != 0 {
			t.Errorf("%v of an existing name: %v %v", typ, a.h.RCode, a.answers)
		}
		a = ask(t, e, "gone."+testZone, typ, qopts{})
		if a.h.RCode != dnsmessage.RCodeNameError {
			t.Errorf("%v of a name that does not exist: %v", typ, a.h.RCode)
		}
	}
	for _, typ := range []dnsmessage.Type{dnsmessage.TypeNS, dnsmessage.TypeMX, dnsmessage.Type(10), dnsmessage.TypeALL, dnsmessage.TypeAXFR, dnsmessage.Type(43) /* DS */, dnsmessage.Type(48) /* DNSKEY */} {
		a := ask(t, e, "web."+testZone, typ, qopts{})
		if a.h.RCode != dnsmessage.RCodeRefused || len(a.answers) != 0 {
			t.Errorf("%v: %v %v", typ, a.h.RCode, a.answers)
		}
	}
	if a := ask(t, e, "web."+testZone, dnsmessage.TypePTR, qopts{}); a.h.RCode != dnsmessage.RCodeNameError {
		t.Errorf("PTR: %v", a.h.RCode)
	}
	if a := ask(t, e, "web."+testZone, dnsmessage.TypeSOA, qopts{}); a.h.RCode != dnsmessage.RCodeSuccess || len(a.answers) != 0 {
		t.Errorf("SOA below the apex: %v %v", a.h.RCode, a.answers)
	}
	if got := e.ctr.refusedType.Load(); got != 7 {
		t.Errorf("refused counter %d", got)
	}
}

func TestAMachineThatIsNotIsolatedRefusesWhatIsNotItsZone(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeZone))
	if a := ask(t, e, "web."+testZone, dnsmessage.TypeA, qopts{}); a.h.RCode != dnsmessage.RCodeSuccess || addrsOf(a)[0] != "10.99.1.2" {
		t.Errorf("%+v", a)
	}
	if a := ask(t, e, "example.org", dnsmessage.TypeA, qopts{}); a.h.RCode != dnsmessage.RCodeRefused {
		t.Errorf("a name that is not routed here: %v", a.h.RCode)
	}
}

func TestEDNS(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	a := ask(t, e, "web."+testZone, dnsmessage.TypeA, qopts{opt: true, optSize: 4096})
	if a.opt == nil || int(a.opt.Header.Class) != 1232 {
		t.Fatalf("the answer's OPT clamps to 1232: %+v", a.opt)
	}
	// version 1 is BADVERS: rcode 16, whose upper bits are in the OPT
	a = ask(t, e, "web."+testZone, dnsmessage.TypeA, qopts{opt: true, optSize: 1232, optVer: 1})
	if a.opt == nil || a.extRC != 1 || a.h.RCode != 0 || len(a.answers) != 0 {
		t.Fatalf("badvers: rcode %v extended %d answers %v", a.h.RCode, a.extRC, a.answers)
	}
}

func TestTheAnswerIsCutToTheSizeTheClientCanTake(t *testing.T) {
	q := &question{id: 9, rd: true, raw: append(appendName(nil, "web."+testZone), 0, 1, 0, 1)}
	var recs [][]byte
	for i := 0; i < 8; i++ {
		recs = append(recs, rr(typeA, 5, []byte{10, 0, 0, byte(i)}))
	}
	r := &reply{q: q, aa: true, answers: recs}
	full := r.build(0)
	if len(full) < 100 {
		t.Fatal(len(full))
	}
	cut := parse(t, r.build(len(full)-1))
	if !cut.h.Truncated || len(cut.answers) != 0 || cut.q.Name.String() != "web."+testZone+"." {
		t.Fatalf("a message that does not fit is the question alone with TC: %+v", cut.h)
	}
	if got := parse(t, r.build(len(full))); got.h.Truncated || len(got.answers) != 8 {
		t.Fatalf("%+v", got.h)
	}
	// a negative answer that only its SOA keeps from fitting loses the SOA and keeps its rcode
	r = &reply{q: q, aa: true, rcode: rcodeNXDomain, soa: soaRR(testZone, 1)}
	withSOA := r.build(0)
	got := parse(t, r.build(len(withSOA)-1))
	if got.h.Truncated || got.h.RCode != dnsmessage.RCodeNameError || len(got.auth) != 0 {
		t.Fatalf("%+v %v", got.h, got.auth)
	}
}

func TestALongNameKeepsItsNegativeAnswerWithinFiveHundredAndTwelveBytes(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	long := strings.Repeat(strings.Repeat("a", 62)+".", 3) + strings.Repeat("b", 46) + "." + testZone
	if len(long) != 252 {
		t.Fatal(len(long))
	}
	out, _ := e.answer(query(t, long, dnsmessage.TypeA, qopts{}), false)
	if len(out) > 512 {
		t.Fatalf("%d bytes", len(out))
	}
	if a := parse(t, out); a.h.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("%v", a.h.RCode)
	}
}

func TestACaseRandomisedNameIsEchoed(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	a := ask(t, e, "WeB."+testZone, dnsmessage.TypeA, qopts{})
	if a.q.Name.String() != "WeB."+testZone+"." {
		t.Fatalf("the question is echoed as it was asked (0x20 case randomisation): %s", a.q.Name)
	}
}

func TestMalformedQueries(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	good := query(t, "web."+testZone, dnsmessage.TypeA, qopts{rd: true})

	// shorter than a header: dropped
	if out, _ := e.answer(good[:11], false); out != nil {
		t.Errorf("a short message is dropped")
	}
	// a response is never answered
	resp := append([]byte{}, good...)
	resp[2] |= 0x80
	if out, _ := e.answer(resp, false); out != nil {
		t.Errorf("a response is dropped")
	}
	rcodeOf := func(msg []byte) dnsmessage.RCode {
		out, _ := e.answer(msg, false)
		if out == nil {
			t.Fatalf("no answer to % x", msg)
		}
		return parse(t, out).h.RCode
	}
	// a question count other than one, answers in a query
	two := append([]byte{}, good...)
	binary.BigEndian.PutUint16(two[4:], 2)
	if r := rcodeOf(two); r != dnsmessage.RCodeFormatError {
		t.Errorf("two questions: %v", r)
	}
	zero := append([]byte{}, good...)
	binary.BigEndian.PutUint16(zero[4:], 0)
	if r := rcodeOf(zero); r != dnsmessage.RCodeFormatError {
		t.Errorf("no question: %v", r)
	}
	withAnswer := append([]byte{}, good...)
	binary.BigEndian.PutUint16(withAnswer[6:], 1)
	if r := rcodeOf(withAnswer); r != dnsmessage.RCodeFormatError {
		t.Errorf("an answer in a query: %v", r)
	}
	// another opcode
	if r := rcodeOf(query(t, "web."+testZone, dnsmessage.TypeA, qopts{opcode: 4})); r != dnsmessage.RCodeNotImplemented {
		t.Errorf("NOTIFY: %v", r)
	}
	// a compression pointer in the question
	ptr := append([]byte{}, good[:12]...)
	ptr = append(ptr, 0xC0, 0x0C, 0, 1, 0, 1)
	if r := rcodeOf(ptr); r != dnsmessage.RCodeFormatError {
		t.Errorf("pointer: %v", r)
	}
	// a label that runs past the message; a truncated question
	if r := rcodeOf(append(append([]byte{}, good[:12]...), 9, 'a', 'b')); r != dnsmessage.RCodeFormatError {
		t.Errorf("long label: %v", r)
	}
	if r := rcodeOf(good[:len(good)-2]); r != dnsmessage.RCodeFormatError {
		t.Errorf("no class: %v", r)
	}
	// bytes in a name that no host name has
	for _, raw := range []string{"\x03a b\x00", "\x03a\\b\x00", "\x01\x00\x00"} {
		if r := rcodeOf(query(t, "web."+testZone, dnsmessage.TypeA, qopts{rawName: raw})); r != dnsmessage.RCodeFormatError {
			t.Errorf("%q: %v", raw, r)
		}
	}
	// trailing bytes
	if r := rcodeOf(append(append([]byte{}, good...), 0)); r != dnsmessage.RCodeFormatError {
		t.Errorf("trailing: %v", r)
	}
	// more than 512 bytes, over UDP or TCP
	big := append([]byte{}, good...)
	for len(big) < 513 {
		big = append(big, 0)
	}
	if r := rcodeOf(big); r != dnsmessage.RCodeFormatError {
		t.Errorf("513 bytes: %v", r)
	}
	// a name of 254 characters, and one of 128 labels
	if r := rcodeOf(query(t, "web."+testZone, dnsmessage.TypeA, qopts{rawName: strings.Repeat("\x3f"+strings.Repeat("a", 63), 4) + "\x00"})); r != dnsmessage.RCodeFormatError {
		t.Errorf("a long name: %v", r)
	}
	if r := rcodeOf(query(t, "web."+testZone, dnsmessage.TypeA, qopts{rawName: strings.Repeat("\x01a", 128) + "\x00"})); r != dnsmessage.RCodeFormatError {
		t.Errorf("128 labels: %v", r)
	}
	// a class that is not IN
	if r := rcodeOf(query(t, "web."+testZone, dnsmessage.TypeA, qopts{class: dnsmessage.ClassCHAOS})); r != dnsmessage.RCodeRefused {
		t.Errorf("CHAOS: %v", r)
	}
	if e.ctr.malformed.Load() == 0 {
		t.Errorf("malformed messages are counted")
	}
}

func TestTheRootAndUnderscoreNames(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	// Names that cannot be looked up at all are answered here and go nowhere (the asker would fail the test).
	e.fwd = askerFunc(func(string, uint16) outwardResult {
		t.Error("a name that can't be looked up was sent to the host")
		return outwardResult{}
	})
	if a := ask(t, e, "", dnsmessage.TypeNS, qopts{}); a.h.RCode != dnsmessage.RCodeNameError {
		t.Errorf("the root: %v", a.h.RCode)
	}
	if a := ask(t, e, "_dmarc.example.org", dnsmessage.TypeA, qopts{}); a.h.RCode != dnsmessage.RCodeNameError {
		t.Errorf("an underscore label is not looked up: %v", a.h.RCode)
	}
	if a := ask(t, e, "_acme-challenge."+testZone, dnsmessage.TypeA, qopts{}); a.h.RCode != dnsmessage.RCodeNameError {
		t.Errorf("an underscore label is a name: %v", a.h.RCode)
	}
}

func TestTheBucketDropsTheQuestionsOfAFlood(t *testing.T) {
	now := time.Unix(1000, 0)
	e := testEngine(t, testConfig(api.ResolverModeAll))
	e.now = func() time.Time { return now }
	q := query(t, "web."+testZone, dnsmessage.TypeA, qopts{})
	var dropped int
	for i := 0; i < 2500; i++ {
		if out, limited := e.answer(q, false); out == nil && limited {
			dropped++
		}
	}
	if dropped != 500 || e.ctr.dropped.Load() != 500 {
		t.Fatalf("dropped %d (counter %d), want 500 after the burst of 2000", dropped, e.ctr.dropped.Load())
	}
	now = now.Add(time.Second)
	if out, _ := e.answer(q, false); out == nil {
		t.Fatal("a second later the bucket has refilled")
	}
}

func TestSourcesThatAreNotThisMachineAreNotAnswered(t *testing.T) {
	own := &ownAddrs{get: func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("10.99.1.2"), Mask: net.CIDRMask(24, 32)}, &net.IPAddr{IP: net.ParseIP("fd00::2")}}, nil
	}}
	for a, want := range map[string]bool{"127.0.0.1": true, "127.0.0.57": true, "::1": true, "::ffff:127.0.0.1": true, "10.99.1.2": true, "fd00::2": true, "10.99.1.3": false, "8.8.8.8": false, "fd00::3": false} {
		if got := own.has(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v, want %v", a, got, want)
		}
	}
	e := testEngine(t, testConfig(api.ResolverModeAll))
	s, err := startDNS(e, "127.0.0.1:0", own)
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	if !s.fromHere(&net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 4000}) || s.fromHere(&net.UDPAddr{IP: net.ParseIP("10.99.1.9"), Port: 4000}) || s.fromHere(&net.TCPAddr{IP: net.ParseIP("10.99.1.9")}) {
		t.Fatal("source check")
	}
	if e.ctr.foreign.Load() != 2 {
		t.Fatalf("foreign %d", e.ctr.foreign.Load())
	}
}

func TestTheSocketsAnswerOverUDPAndTCP(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	s, err := startDNS(e, "127.0.0.1:0", &ownAddrs{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	q := query(t, "web."+testZone, dnsmessage.TypeA, qopts{rd: true})

	c, err := net.Dial("udp", s.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write(q); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 600)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := addrsOf(parse(t, buf[:n])); len(got) != 1 || got[0] != "10.99.1.2" {
		t.Fatalf("udp: %v", got)
	}

	tc, err := net.Dial("tcp", s.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	_ = tc.SetDeadline(time.Now().Add(3 * time.Second))
	for i := 0; i < 3; i++ { // several questions on one connection
		l := make([]byte, 2)
		binary.BigEndian.PutUint16(l, uint16(len(q)))
		if _, err := tc.Write(append(l, q...)); err != nil {
			t.Fatal(err)
		}
		if _, err := readFull(tc, l); err != nil {
			t.Fatal(err)
		}
		resp := make([]byte, binary.BigEndian.Uint16(l))
		if _, err := readFull(tc, resp); err != nil {
			t.Fatal(err)
		}
		if got := addrsOf(parse(t, resp)); len(got) != 1 || got[0] != "10.99.1.2" {
			t.Fatalf("tcp: %v", got)
		}
	}
	// a length over 512 closes the connection
	if _, err := tc.Write([]byte{0x02, 0x01}); err != nil {
		t.Fatal(err)
	}
	if _, err := tc.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection is closed on a message over 512 bytes")
	}
}

func TestOnlyEightConnectionsAreServedAtOnce(t *testing.T) {
	e := testEngine(t, testConfig(api.ResolverModeAll))
	s, err := startDNS(e, "127.0.0.1:0", &ownAddrs{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	for i := 0; i < dnsTCPConns; i++ {
		c, err := net.Dial("tcp", s.addr())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	// let the server count them
	deadline := time.Now().Add(2 * time.Second)
	for s.conn.Load() < dnsTCPConns && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	extra, err := net.Dial("tcp", s.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer extra.Close()
	_ = extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("the ninth connection is closed at once: %v", err)
	}
}

func FuzzResolverQuery(f *testing.F) {
	c := testConfig(api.ResolverModeAll)
	e := newDNSEngine(nil)
	e.table.Store(newResTable(c, nil))
	for _, name := range []string{"web." + testZone, "example.org", "", "a.b.localhost"} {
		for _, typ := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeTXT, dnsmessage.TypeSOA} {
			n, _ := dnsmessage.NewName(name + ".")
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1, RecursionDesired: true})
			_ = b.StartQuestions()
			_ = b.Question(dnsmessage.Question{Name: n, Type: typ, Class: dnsmessage.ClassINET})
			msg, _ := b.Finish()
			f.Add(msg)
		}
	}
	f.Fuzz(func(t *testing.T, msg []byte) {
		e.mu.Lock()
		e.tokens, e.at = dnsBucketMax, time.Time{}
		e.mu.Unlock()
		for _, tcp := range []bool{false, true} {
			out, _ := e.answer(msg, tcp)
			if out == nil {
				continue
			}
			var p dnsmessage.Parser
			h, err := p.Start(out)
			if err != nil {
				t.Fatalf("an answer that does not parse: %v", err)
			}
			if !h.Response {
				t.Fatal("an answer is a response")
			}
			if !tcp && len(out) > 1232 {
				t.Fatalf("a UDP answer of %d bytes", len(out))
			}
		}
	})
}

// With port 0 the system picks the UDP port and TCP must get the same number; an outgoing connection of the machine may hold it, and the
// resolver of a test (or of the fake guest) then asked the system again instead of being down ("already in use" on 127.0.0.1:0, about one
// run in a hundred on a busy machine).
func TestAPortZeroTriesAgainWhenTCPHasThePortOfUDP(t *testing.T) {
	var fails int
	listenTCP = func(network, addr string) (net.Listener, error) {
		if fails < 3 {
			fails++
			return nil, &net.OpError{Op: "listen", Net: network, Err: errors.New("bind: address already in use")}
		}
		return net.Listen(network, addr)
	}
	defer func() { listenTCP = net.Listen }()
	s, err := startDNS(newDNSEngine(nil), "127.0.0.1:0", &ownAddrs{})
	if err != nil {
		t.Fatalf("a port 0 must try again: %v", err)
	}
	s.stop()
	if fails != 3 {
		t.Fatalf("%d failures were made", fails)
	}
}

func TestAPortThatWasAskedForIsNotTriedAgain(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := pc.LocalAddr().String()
	pc.Close()
	var calls int
	listenTCP = func(network, addr string) (net.Listener, error) {
		calls++
		return nil, &net.OpError{Op: "listen", Net: network, Err: errors.New("bind: address already in use")}
	}
	defer func() { listenTCP = net.Listen }()
	if s, err := startDNS(newDNSEngine(nil), addr, &ownAddrs{}); err == nil {
		s.stop()
		t.Fatal("a port that is in use is an error")
	}
	if calls != 1 {
		t.Fatalf("tried %d times", calls)
	}
}
