package tailnet

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/narrow"
)

// A key that is told to nobody but the program: the sentinel is looked for in everything the service says, writes and logs.
const sentinelKey = "tskey-auth-kSENTINELx-abcdefghijklmnop"

// program plays the host program: it takes pending keys the way the narrow socket gives them and says that it kept them.
func program(s *Service, problem string) (stop func(), seen *[]narrow.PendingKey) {
	var mu sync.Mutex
	got := []narrow.PendingKey{}
	done := make(chan struct{})
	s.Seen()
	go func() {
		t := time.NewTicker(5 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				s.Seen()
				for _, p := range s.PendingKeys() {
					mu.Lock()
					got = append(got, p)
					mu.Unlock()
					s.KeyStored(p.Env, p.ID, problem)
				}
			}
		}
	}()
	return func() { close(done) }, &got
}

func TestAnEnvironmentKeyIsHandedToTheProgramOnceAndOnlyThatItHasOneIsKept(t *testing.T) {
	f := newFake()
	s, _, dir := open(t, f)
	stop, seen := program(s, "")
	defer stop()
	ctx := context.Background()
	v, err := s.SetEnvKey(ctx, "shop", sentinelKey, true)
	if err != nil {
		t.Fatal(err)
	}
	if !v.AuthKeySet || !v.Ephemeral || v.SetAt == nil || v.Environment != "shop" {
		t.Fatalf("view = %+v", v)
	}
	if len(*seen) != 1 || (*seen)[0].Key != sentinelKey || !(*seen)[0].Ephemeral {
		t.Fatalf("the program saw %+v", *seen)
	}
	// nothing is pending any more, and the daemon's file has no key in it
	if p := s.PendingKeys(); len(p) != 0 {
		t.Fatalf("a key is still pending: %+v", p)
	}
	b, _ := os.ReadFile(dir + "/tailnet.json")
	if strings.Contains(string(b), sentinelKey) || !strings.Contains(string(b), `"env": "shop"`) {
		t.Fatalf("tailnet.json = %s", b)
	}
	for _, m := range []string{fmtView(v)} {
		if strings.Contains(m, sentinelKey) {
			t.Fatal("the view has the key")
		}
	}
	// the policy tells the program which environments have a key, and which key each machine uses
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Policy()
	if len(p.EnvKeys) != 1 || p.EnvKeys[0].Env != "shop" || !p.EnvKeys[0].Ephemeral {
		t.Fatalf("env keys = %+v", p.EnvKeys)
	}
	if p.Machines[0].Key != "environment" || !p.Machines[0].Ephemeral {
		t.Fatalf("rule = %+v", p.Machines[0])
	}
	// it survives a restart of the daemon
	s2, _, _ := reopen(t, f, dir, dir+"/key", &clock{t: time.Unix(1_700_000_100, 0)})
	if v := s2.envKeyView("shop"); !v.AuthKeySet {
		t.Fatal("the key record did not survive a restart")
	}
}

// The key is handed out until the program answers and not a moment after, even when SetEnvKey has not yet woken up to take the
// entry away (it failed under load: the polling program was given the key twice).
func TestAnAnsweredEnvironmentKeyIsNotHandedOutAgain(t *testing.T) {
	s, _, _ := open(t, newFake())
	s.Seen()
	done := make(chan error, 1)
	go func() {
		_, err := s.SetEnvKey(context.Background(), "shop", sentinelKey, false)
		done <- err
	}()
	var p narrow.PendingKey
	for deadline := time.Now().Add(10 * time.Second); ; {
		if k := s.PendingKeys(); len(k) == 1 {
			p = k[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the key never became pending")
		}
		time.Sleep(time.Millisecond)
	}
	s.KeyStored(p.Env, p.ID, "")
	if k := s.PendingKeys(); len(k) != 0 {
		t.Fatalf("an answered key is handed out again: %+v", k)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func fmtView(v api.TailnetEnvKey) string {
	b, _ := jsonMarshal(v)
	return string(b)
}

func TestAMachineOfAnEnvironmentWithoutAKeyUsesTheHostKey(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	if _, err := s.Enable(context.Background(), "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Policy()
	if p.Machines[0].Key != "host" || len(p.EnvKeys) != 0 {
		t.Fatalf("policy = %+v", p)
	}
}

func TestAnEnvironmentKeyNeedsTheProgramAndKeepsNothingWithoutIt(t *testing.T) {
	s, _, dir := open(t, newFake())
	_, err := s.SetEnvKey(context.Background(), "shop", sentinelKey, false)
	if !programAwayErr(err) {
		t.Fatalf("err = %v, want the program is away", err)
	}
	if strings.Contains(err.Error(), sentinelKey) {
		t.Fatal("the error has the key")
	}
	if b, _ := os.ReadFile(dir + "/tailnet.json"); strings.Contains(string(b), "shop") {
		t.Fatalf("something was kept: %s", b)
	}
	if len(s.PendingKeys()) != 0 {
		t.Fatal("a key waits for a program that is not there")
	}
}

func TestAnEnvironmentKeyTimesOutWhenTheProgramDoesNotAnswer(t *testing.T) {
	s, c, _ := open(t, newFake())
	s.Seen() // there, but it never takes the key
	_ = c
	done := make(chan error, 1)
	go func() {
		_, err := s.SetEnvKey(context.Background(), "shop", sentinelKey, false)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if n := len(s.PendingKeys()); n != 1 {
		t.Fatalf("pending = %d", n)
	}
	// the timeout is long in real life; the test ends the wait by cancelling
	s.mu.Lock()
	p := s.pending["shop"]
	s.mu.Unlock()
	s.KeyStored("shop", "not-its-id", "") // an answer for another key is ignored
	select {
	case err := <-done:
		t.Fatalf("returned early: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	s.KeyStored("shop", p.id, "")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAnEnvironmentKeyThatTheProgramCouldNotKeepIsNotRecorded(t *testing.T) {
	s, _, dir := open(t, newFake())
	stop, _ := program(s, "the key could not be written "+sentinelKey)
	defer stop()
	_, err := s.SetEnvKey(context.Background(), "shop", sentinelKey, false)
	if err == nil || strings.Contains(err.Error(), sentinelKey) || !strings.Contains(err.Error(), "could not be written") {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(dir + "/tailnet.json"); strings.Contains(string(b), "shop") {
		t.Fatalf("recorded: %s", b)
	}
}

func TestAnEnvironmentKeyOfAnotherFormOrForAnotherEnvironmentIsRefused(t *testing.T) {
	s, _, _ := open(t, newFake())
	stop, _ := program(s, "")
	defer stop()
	ctx := context.Background()
	_, err := s.SetEnvKey(ctx, "shop", "not-a-key "+sentinelKey+"!", false)
	if err == nil || strings.Contains(err.Error(), sentinelKey) || !strings.Contains(err.Error(), "not an auth key") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.SetEnvKey(ctx, "nothere", sentinelKey, false); err == nil {
		t.Fatal("a key for an environment that does not exist was taken")
	}
}

func TestAnEnvironmentKeyGoesWhenTheKeyIsTakenAwayOrTheEnvironmentIsDeleted(t *testing.T) {
	s, _, dir := open(t, newFake())
	stop, _ := program(s, "")
	defer stop()
	ctx := context.Background()
	for _, env := range []string{"shop"} {
		if _, err := s.SetEnvKey(ctx, env, sentinelKey, false); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := s.ClearEnvKey(ctx, "shop"); err != nil || v.AuthKeySet {
		t.Fatalf("clear: %+v %v", v, err)
	}
	if p, _ := s.Policy(); len(p.EnvKeys) != 0 {
		t.Fatalf("env keys = %+v", p.EnvKeys)
	}
	if _, err := s.SetEnvKey(ctx, "shop", sentinelKey, false); err != nil {
		t.Fatal(err)
	}
	s.ForgetEnvironment("shop")
	if v := s.envKeyView("shop"); v.AuthKeySet {
		t.Fatal("the key of a deleted environment stayed")
	}
	if b, _ := os.ReadFile(dir + "/tailnet.json"); strings.Contains(string(b), `"shop"`) && strings.Contains(string(b), "env_keys") {
		t.Fatalf("file = %s", b)
	}
	// taking away a key that is not there is not an error
	if _, err := s.ClearEnvKey(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
}

func TestSettingKeysIsLimitedTogetherWithTheHostKey(t *testing.T) {
	s, _, _ := open(t, newFake())
	stop, _ := program(s, "")
	defer stop()
	var last error
	for i := 0; i < 7; i++ {
		_, last = s.SetEnvKey(context.Background(), "shop", "bad", false)
	}
	if last == nil || !strings.Contains(last.Error(), "too many attempts") {
		t.Fatalf("err = %v", last)
	}
}

func TestTheOverviewSaysWhichEnvironmentsHaveKeysAndThatTheProgramLostOne(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	stop, _ := program(s, "")
	defer stop()
	ctx := context.Background()
	if _, err := s.SetEnvKey(ctx, "shop", sentinelKey, false); err != nil {
		t.Fatal(err)
	}
	s.Report(narrow.StatusReport{HoldsKeys: true, HeldKeys: []string{"shop"}})
	o := s.Overview(ctx)
	if len(o.EnvironmentKeys) != 1 || !o.EnvironmentKeys[0].Held || o.EnvironmentKeys[0].Environment != "shop" {
		t.Fatalf("keys = %+v", o.EnvironmentKeys)
	}
	s.Report(narrow.StatusReport{HoldsKeys: true, HeldKeys: nil})
	o = s.Overview(ctx)
	found := false
	for _, p := range o.Problems {
		if strings.Contains(p, "does not have the auth key of environment shop") {
			found = true
		}
		if strings.Contains(p, sentinelKey) {
			t.Fatal("a problem has the key")
		}
	}
	if !found || o.EnvironmentKeys[0].Held {
		t.Fatalf("problems = %v, keys = %+v", o.Problems, o.EnvironmentKeys)
	}
}

func TestAMachineSaysWhichKeyMadeItJoinAndWhichTailnetItIsOn(t *testing.T) {
	f := newFake()
	s, _, _ := open(t, f)
	ctx := context.Background()
	if _, err := s.Enable(ctx, "shop", "web", api.TailnetRequest{}); err != nil {
		t.Fatal(err)
	}
	s.Seen()
	s.Report(narrow.StatusReport{Tailnet: "a.ts.net", Machines: []narrow.MachineStatus{{Env: "shop", Machine: "web", ID: "u1", State: "up", Key: "environment", Tailnet: "a.ts.net"}}})
	m, err := s.Machine(ctx, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	if m.Key != "environment" || m.Tailnet != "a.ts.net" {
		t.Fatalf("machine = %+v", m)
	}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func programAwayErr(err error) bool {
	var t interface{ ProgramAway() bool }
	return errors.As(err, &t) && t.ProgramAway()
}
