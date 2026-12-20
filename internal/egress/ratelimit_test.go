package egress_test

import (
	"bytes"
	"crypto/rand"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
)

// limits.bytes_per_second (docs/egress.md): a machine is held to a byte rate, in each direction, whichever way its connection
// goes out. The rate here is 256 KiB a second; the bucket holds a quarter second (64 KiB), so 512 KiB take (512-64)/256 = 1.75 s.

const (
	testRate    = 256 << 10
	testPayload = 512 << 10
	minDuration = 1400 * time.Millisecond // 1.75 s less what a scheduler may take off
	maxDuration = 9 * time.Second
)

func bigPlainOrigin(r *rig, payload []byte) {
	r.net.Name("big.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "POST" {
			b, _ := io.ReadAll(req.Body)
			if !bytes.Equal(b, payload) {
				http.Error(w, "differs", 500)
				return
			}
			io.WriteString(w, "same")
			return
		}
		w.Write(payload)
	}))
}

func timedGet(t *testing.T, c *http.Client, u string, want []byte) time.Duration {
	t.Helper()
	start := time.Now()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the download differs (%d bytes of %d, %v)", len(got), len(want), err)
	}
	return time.Since(start)
}

func timedPost(t *testing.T, c *http.Client, u string, body []byte) time.Duration {
	t.Helper()
	start := time.Now()
	resp, err := c.Post(u, "application/octet-stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "same" {
		t.Fatalf("the upload: %d %q", resp.StatusCode, b)
	}
	return time.Since(start)
}

func TestTheDaemonsRateHoldsAMachineInBothDirectionsThroughTheProxy(t *testing.T) {
	r := newRig(t, egress.Config{Limits: egress.Limits{BytesPerSecond: testRate}})
	payload := make([]byte, testPayload)
	_, _ = rand.Read(payload)
	bigPlainOrigin(r, payload)
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "big.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	c := r.client()
	if d := timedGet(t, c, "http://big.example.org/down", payload); d < minDuration || d > maxDuration {
		t.Errorf("512 KiB down at 256 KiB/s took %v, want about 1.75s", d)
	}
	if d := timedPost(t, c, "http://big.example.org/up", payload); d < minDuration || d > maxDuration {
		t.Errorf("512 KiB up at 256 KiB/s took %v, want about 1.75s", d)
	}
	m, _ := r.svc.MachineEgress("e", "web")
	if m.BytesPerSecond != testRate {
		t.Errorf("the machine's rate is %d", m.BytesPerSecond)
	}
	if m.Counters.BytesIn < testPayload || m.Counters.BytesOut < testPayload {
		t.Errorf("counters %+v", m.Counters)
	}
}

func TestEachDirectionHasItsOwnBucket(t *testing.T) {
	r := newRig(t, egress.Config{Limits: egress.Limits{BytesPerSecond: testRate}})
	payload := make([]byte, testPayload)
	_, _ = rand.Read(payload)
	bigPlainOrigin(r, payload)
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "big.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	c := r.client()
	// An upload and a download at once: with one bucket for both the pair would take 3.5 s; each has its own, so about 1.75 s.
	var wg sync.WaitGroup
	start := time.Now()
	wg.Add(2)
	go func() { defer wg.Done(); timedGet(t, c, "http://big.example.org/down", payload) }()
	go func() { defer wg.Done(); timedPost(t, c, "http://big.example.org/up", payload) }()
	wg.Wait()
	if d := time.Since(start); d < minDuration || d > 3*time.Second {
		t.Errorf("an upload and a download together took %v, want about 1.75s (one bucket each way)", d)
	}
}

func TestTheConnectionsOfAMachineShareItsRate(t *testing.T) {
	r := newRig(t, egress.Config{Limits: egress.Limits{BytesPerSecond: testRate}})
	payload := make([]byte, testPayload)
	_, _ = rand.Read(payload)
	bigPlainOrigin(r, payload)
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "big.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	c := r.client()
	// Two downloads at once share one bucket: 1 MiB less the burst takes (1024-64)/256 = 3.75 s, not 1.75 s.
	var wg sync.WaitGroup
	start := time.Now()
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); timedGet(t, c, "http://big.example.org/down", payload) }()
	}
	wg.Wait()
	if d := time.Since(start); d < 3*time.Second || d > 14*time.Second {
		t.Errorf("two downloads at once took %v, want about 3.75s (they share the machine's rate)", d)
	}
}

func TestNoRateIsNoDelayAndASpecCanAskForLessButNotMore(t *testing.T) {
	r := newRig(t, egress.Config{})
	payload := make([]byte, testPayload)
	_, _ = rand.Read(payload)
	bigPlainOrigin(r, payload)
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "big.example.org", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	c := r.client()
	if d := timedGet(t, c, "http://big.example.org/down", payload); d > time.Second {
		t.Errorf("with no limit 512 KiB took %v", d)
	}
	if m, _ := r.svc.MachineEgress("e", "web"); m.BytesPerSecond != 0 {
		t.Errorf("a rate with no limit set: %d", m.BytesPerSecond)
	}
	// The spec's rate applies at once, to the connections made after it.
	r.svc.SetRates("e", map[string]int64{"web": testRate})
	if m, _ := r.svc.MachineEgress("e", "web"); m.BytesPerSecond != testRate {
		t.Errorf("the spec's rate: %d", m.BytesPerSecond)
	}
	if d := timedGet(t, c, "http://big.example.org/down", payload); d < minDuration || d > maxDuration {
		t.Errorf("with the spec's rate the download took %v, want about 1.75s", d)
	}
	// Dropped from the spec, the limit goes.
	r.svc.SetRates("e", map[string]int64{})
	if m, _ := r.svc.MachineEgress("e", "web"); m.BytesPerSecond != 0 {
		t.Errorf("a rate that the spec dropped: %d", m.BytesPerSecond)
	}
	if d := timedGet(t, c, "http://big.example.org/down", payload); d > time.Second {
		t.Errorf("a limit that the spec dropped still held: %v", d)
	}
}

func TestASpecCannotRaiseTheDaemonsRate(t *testing.T) {
	r := newRig(t, egress.Config{Limits: egress.Limits{BytesPerSecond: testRate}})
	r.svc.SetRates("e", map[string]int64{"web": 100 * testRate})
	if m, _ := r.svc.MachineEgress("e", "web"); m.BytesPerSecond != testRate {
		t.Errorf("the spec asked for more than the daemon allows: %d", m.BytesPerSecond)
	}
	r.svc.SetRates("e", map[string]int64{"web": testRate / 4})
	if m, _ := r.svc.MachineEgress("e", "web"); m.BytesPerSecond != testRate/4 {
		t.Errorf("a lower rate of the spec: %d", m.BytesPerSecond)
	}
	if o := r.svc.Overview(); o.Settings.BytesPerSecond != testRate {
		t.Errorf("the overview says %d", o.Settings.BytesPerSecond)
	}
}

func TestTheSpecsRateSurvivesARestartOfTheDaemon(t *testing.T) {
	dir := t.TempDir()
	cfg := egress.Config{Enabled: true, Ask: true}
	p, err := egress.OpenPolicy(dir+"/egress.json", cfg, egress.NewRefuserWith(func() []netipPrefix { return nil }), nil)
	if err != nil {
		t.Fatal(err)
	}
	p.SyncRates("e", map[string]int64{"web": 5000, "db": 0})
	p2, err := egress.OpenPolicy(dir+"/egress.json", cfg, egress.NewRefuserWith(func() []netipPrefix { return nil }), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := p2.Rate("e", "web"); got != 5000 {
		t.Errorf("web: %d", got)
	}
	if got := p2.Rate("e", "db"); got != 0 {
		t.Errorf("db: %d", got)
	}
	p2.Forget("e")
	p3, _ := egress.OpenPolicy(dir+"/egress.json", cfg, egress.NewRefuserWith(func() []netipPrefix { return nil }), nil)
	if got := p3.Rate("e", "web"); got != 0 {
		t.Errorf("a forgotten environment keeps a rate: %d", got)
	}
}

func TestTheRateHoldsOnTheTransparentWayOut(t *testing.T) {
	r := newTrig(t, egress.Config{Limits: egress.Limits{BytesPerSecond: testRate}})
	payload := make([]byte, testPayload)
	_, _ = rand.Read(payload)
	r.net.Name("big.example.org", "8.8.4.4")
	r.net.HTTP("8.8.4.4", 80, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.Write(payload) }))
	if _, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "8.8.4.4", Ports: []int{80}}, "test"); err != nil {
		t.Fatal(err)
	}
	// Two machines at once: each has its own bucket, so both finish in about 1.75 s (one shared bucket would take 3.5 s).
	var wg sync.WaitGroup
	start := time.Now()
	for _, src := range []string{"127.0.0.2", "127.0.0.3"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, body, err := r.get(src, "8.8.4.4:80", "big.example.org", "/")
			if err != nil || st != 200 || !bytes.Equal([]byte(body), payload) {
				t.Errorf("%s: %d %d bytes %v", src, st, len(body), err)
			}
		}()
	}
	wg.Wait()
	if d := time.Since(start); d < minDuration || d > 3*time.Second {
		t.Errorf("two machines at 256 KiB/s each took %v, want about 1.75s", d)
	}
}

func TestTheRateHoldsOnAnInspectedConnection(t *testing.T) {
	r := newIRig(t, true, func(o *egress.Options) { o.Config.Limits.BytesPerSecond = testRate })
	r.inspectRule(provapi.EgressRuleRequest{Methods: []string{"GET"}})
	c := r.client()
	start := time.Now()
	resp, err := c.Get("https://api.example.org/big")
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil || n != 512<<10 {
		t.Fatalf("%d bytes, %v", n, err)
	}
	if d := time.Since(start); d < minDuration || d > maxDuration {
		t.Errorf("512 KiB at 256 KiB/s took %v through the inspection, want about 1.75s", d)
	}
}
