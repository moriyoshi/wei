package volumes_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/volumes"
)

func askRig(t *testing.T, hold time.Duration, machines ...string) *rig {
	t.Helper()
	r := newRigWith(t, func(o *volumes.Options) {
		o.AskNonMembers = true
		o.AskHold = hold
	}, machines...)
	return r
}

// asking is one `wei-agent volume ...` of a machine, run in the background: it waits while a person has not answered.
type asking struct {
	done chan struct{}
	code int
	out  string
	errb string
}

func (r *rig) agentReady(machine string) {
	r.t.Helper()
	r.s.Reconcile(context.Background()) // attaches the agent's control stream: the program's request comes in through it
	eventually(r.t, machine+"'s control stream", func() string {
		if code, _, errb := r.cmd(machine, "list"); code != 0 {
			return errb
		}
		return ""
	})
}

func (r *rig) cmd(machine string, args ...string) (int, string, string) {
	sock := r.h.ms[machine].g.VolumesSocket()
	var out, errb bytes.Buffer
	code := guest.VolumeMain(append([]string{"--socket", sock}, args...), &out, &errb, func(string) string { return "" })
	return code, out.String(), errb.String()
}

func (r *rig) ask(machine string, args ...string) *asking {
	a := &asking{done: make(chan struct{})}
	go func() {
		defer close(a.done)
		a.code, a.out, a.errb = r.cmd(machine, args...)
	}()
	return a
}

func (a *asking) wait(t *testing.T) {
	t.Helper()
	select {
	case <-a.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the program's request was not answered")
	}
}

// waiting returns the requests that wait, once n do.
func (r *rig) waiting(n int) []api.VolumeAsk {
	r.t.Helper()
	var got []api.VolumeAsk
	eventually(r.t, "requests wait", func() string {
		got = nil
		for _, a := range r.s.Requests("shop") {
			if a.State == api.VolumeAskWaiting {
				got = append(got, a)
			}
		}
		if len(got) != n {
			return "not yet"
		}
		return ""
	})
	return got
}

func secretVolume(r *rig, name string) {
	r.create(api.VolumeRequest{Name: api.Name(name), Kind: api.VolumeSecret, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
}

// A program in a machine that is not a member asks; a card waits; a person allows once; the files come; when the machine stops, it ends.
func TestANonMembersRequestWaitsForAPersonWhoAllowsItOnce(t *testing.T) {
	r := askRig(t, time.Minute, "web", "other")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.agentReady("web")
	a := r.ask("web", "mount", "app", "/srv/app")
	card := r.waiting(1)[0]
	if card.Machine != "web" || card.Volume != "app" || card.Kind != api.VolumeConfig || card.Path != "/srv/app" || card.Attempts != 1 || card.ID == "" {
		t.Fatalf("the card: %+v", card)
	}
	select {
	case <-a.done:
		t.Fatal("the request was answered before a person did")
	case <-time.After(150 * time.Millisecond):
	}
	if r.h.exists("web", "/srv/app/k") {
		t.Fatal("the files are there before a person allowed")
	}
	// The cap on what a card can ask for: read-write for a config volume is refused, naming the field.
	_, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow", Access: api.VolumeRW}, "socket")
	var ee *engine.Error
	if !errors.As(err, &ee) || len(ee.Fields) == 0 || ee.Fields[0].Pointer != "/access" {
		t.Fatalf("rw for a config volume: %v", err)
	}
	got, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow"}, "socket")
	if err != nil || got.State != api.VolumeAskAllowed || got.Scope != "once" || got.Access != api.VolumeRO || got.DecidedBy != "socket" {
		t.Fatalf("decide: %+v %v", got, err)
	}
	a.wait(t)
	if a.code != 0 || !strings.Contains(a.out, "/srv/app") {
		t.Fatalf("the program: %d %q %q", a.code, a.out, a.errb)
	}
	r.wantFile("web", "/srv/app/k", "v")
	// Another machine has nothing; the volume lists the machine as a member of a one-time kind.
	if r.h.exists("other", "/mnt/volumes/app/k") {
		t.Fatal("another machine got the files")
	}
	v, _ := r.s.Get(ctx, "shop", "app")
	if len(v.Members) != 1 || v.Members[0].Source != api.MemberSourceRequest || v.Members[0].Machine != "web" {
		t.Fatalf("members: %+v", v.Members)
	}
	// The same decision again is the same answer; the opposite is too late.
	if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow"}, "web"); err != nil {
		t.Errorf("the same answer again: %v", err)
	}
	_, err = r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "deny"}, "web")
	if !errors.As(err, &ee) || ee.Code != api.CodeAlreadyDecided {
		t.Errorf("the opposite: %v", err)
	}
	// The machine stops: what was allowed once ends, and the files go.
	r.h.stop("web")
	r.s.Reconcile(ctx)
	v, _ = r.s.Get(ctx, "shop", "app")
	if len(v.Members) != 0 {
		t.Fatalf("the one-time member stays after the machine stopped: %+v", v.Members)
	}
	// The audit has the ask, the decision (by a person) and the end.
	var kinds []string
	for _, e := range r.changes().Entries {
		kinds = append(kinds, e.Action+"/"+e.Outcome+"/"+e.ByClass)
	}
	for _, want := range []string{"ask/waiting/machine", "decide/ok/person", "mount/ok/machine", "unmount/ok/daemon"} {
		if !strings.Contains(strings.Join(kinds, " "), want) {
			t.Errorf("no audit line %q in %v", want, kinds)
		}
	}
}

// A machine that stops and starts again between two passes of the reconcile loop is never seen stopped (halt and up on a real Incus
// take seconds); what was allowed once ends with its agent's session all the same.
func TestWhatWasAllowedOnceEndsWithAMachineThatStoppedAndStartedAgainUnseen(t *testing.T) {
	r := askRig(t, time.Minute, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.agentReady("web")
	a := r.ask("web", "mount", "app", "/srv/app")
	card := r.waiting(1)[0]
	if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow"}, "socket"); err != nil {
		t.Fatal(err)
	}
	a.wait(t)
	r.h.stop("web")
	r.h.start("web") // the loop never looked in between
	eventually(t, "the one-time member to end", func() string {
		r.s.Reconcile(ctx)
		if v, _ := r.s.Get(ctx, "shop", "app"); len(v.Members) != 0 {
			return fmt.Sprintf("%+v", v.Members)
		}
		return ""
	})
	// What it asks for now is a new request, and gets what that one says.
	r.agentReady("web")
	b := r.ask("web", "mount", "app", "/srv/other")
	card = r.waiting(1)[0]
	if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow"}, "socket"); err != nil {
		t.Fatal(err)
	}
	b.wait(t)
	r.s.Reconcile(ctx)
	v, _ := r.s.Get(ctx, "shop", "app")
	if len(v.Members) != 1 || v.Members[0].Path != "/srv/other" {
		t.Fatalf("members after the second request: %+v", v.Members)
	}
}

// What was allowed once ends with the start of the machine it was allowed in, also when the daemon was down while the machine stopped and
// started again: the daemon saw neither the stop nor the end of the agent's session, and the machine looks as it did. The agent's session
// says which start of the machine it is (its hello), and the grant remembers it.
func TestWhatWasAllowedOnceEndsWhenTheMachineStartedAgainWhileTheDaemonWasDown(t *testing.T) {
	for _, tc := range []struct {
		name         string
		after        string // the start of the machine when the daemon is back
		stillAllowed bool
	}{
		{"the machine started again", "boot-2", false},
		{"only the agent started again", "boot-1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := askRig(t, time.Minute, "web")
			ctx := context.Background()
			r.h.ms["web"].g.Srv.SetVolumesStartID(func() string { return "boot-1" })
			r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
			r.agentReady("web")
			a := r.ask("web", "mount", "app", "/srv/app")
			card := r.waiting(1)[0]
			if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow"}, "socket"); err != nil {
				t.Fatal(err)
			}
			a.wait(t)
			r.wantFile("web", "/srv/app/k", "v")
			// The daemon goes away; the machine stops and starts while it is gone (a new guest agent, a new start).
			r.h.stop("web")
			r.h.start("web")
			r.h.ms["web"].g.Srv.SetVolumesStartID(func() string { return tc.after })
			r.reopen()
			for i := 0; i < 3; i++ {
				r.s.Reconcile(ctx)
			}
			eventually(t, "the grant to be as it should be", func() string {
				r.s.Reconcile(ctx)
				v, _ := r.s.Get(ctx, "shop", "app")
				if tc.stillAllowed && len(v.Members) != 1 {
					return fmt.Sprintf("the grant ended although the machine did not start again: %+v", v.Members)
				}
				if !tc.stillAllowed && len(v.Members) != 0 {
					return fmt.Sprintf("members: %+v", v.Members)
				}
				return ""
			})
			if tc.stillAllowed {
				return
			}
			// The files went with it.
			r.wantGone("web", "/srv/app/k")
		})
	}
}

// "Allow as a member" makes the machine a member for good, with the access the person chose, at the path that was asked.
func TestANonMembersRequestAllowedAsAMemberStays(t *testing.T) {
	r := askRig(t, time.Minute, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "shared", Kind: api.VolumeShared})
	r.agentReady("web")
	a := r.ask("web", "mount", "shared", "/srv/x")
	card := r.waiting(1)[0]
	if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow", Scope: "member", Access: api.VolumeRW}, "web"); err != nil {
		t.Fatal(err)
	}
	a.wait(t)
	if a.code != 0 {
		t.Fatalf("%d %q %q", a.code, a.out, a.errb)
	}
	v, _ := r.s.Get(ctx, "shop", "shared")
	if len(v.Members) != 1 || v.Members[0].Source != "person" || v.Members[0].Path != "/srv/x" || v.Members[0].Access != api.VolumeRW || v.Members[0].Mount != api.MountAuto {
		t.Fatalf("members: %+v", v.Members)
	}
	r.h.stop("web")
	r.s.Reconcile(ctx)
	if v, _ := r.s.Get(ctx, "shop", "shared"); len(v.Members) != 1 {
		t.Fatalf("a member is dropped when the machine stops: %+v", v.Members)
	}
}

func TestADeniedRequestIsRefusedAtOnceForAWhile(t *testing.T) {
	r := askRig(t, time.Minute, "web")
	ctx := context.Background()
	secretVolume(r, "private")
	r.agentReady("web")
	a := r.ask("web", "mount", "private")
	card := r.waiting(1)[0]
	if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "deny"}, "web"); err != nil {
		t.Fatal(err)
	}
	a.wait(t)
	if a.code == 0 || !strings.Contains(a.errb, api.CodeVolumeDenied) || !strings.Contains(a.errb, "private") {
		t.Fatalf("%d %q", a.code, a.errb)
	}
	// The same request again is refused without a new card.
	code, _, errb := r.cmd("web", "mount", "private")
	if code == 0 || !strings.Contains(errb, api.CodeVolumeDenied) {
		t.Fatalf("the same request: %d %q", code, errb)
	}
	if n := len(r.waiting(0)); n != 0 {
		t.Fatal("a card was made again")
	}
	// A denial gives nothing: a deny with a scope is a mistake that is refused naming the field.
	_, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "deny", Scope: "once"}, "web")
	var ee *engine.Error
	if !errors.As(err, &ee) {
		t.Errorf("a deny with a scope: %v", err)
	}
	if r.h.exists("web", "/mnt/volumes/private/k") {
		t.Fatal("the secret reached a machine that was refused")
	}
}

func TestARequestNobodyAnswersExpiresAndAMemberAnswerStillApplies(t *testing.T) {
	r := askRig(t, 300*time.Millisecond, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.agentReady("web")
	a := r.ask("web", "mount", "app")
	card := r.waiting(1)[0]
	a.wait(t)
	if a.code == 0 || !strings.Contains(a.errb, "nobody answered") || !strings.Contains(a.errb, api.CodeVolumeNotMember) {
		t.Fatalf("%d %q", a.code, a.errb)
	}
	got := r.s.Requests("shop")
	if len(got) != 1 || got[0].State != api.VolumeAskExpired {
		t.Fatalf("the card: %+v", got)
	}
	// The program is gone: "once" has nobody to give the volume to; "member" still makes the machine a member.
	_, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow"}, "web")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeVolumeAskExpired {
		t.Fatalf("once, late: %v", err)
	}
	if _, err := r.s.Decide(ctx, "shop", card.ID, api.VolumeAskDecision{Decision: "allow", Scope: "member"}, "web"); err != nil {
		t.Fatal(err)
	}
	r.wantFile("web", "/mnt/volumes/app/k", "v")
}

// One card for the same request made again, a bounded number of cards for a machine, and nothing for what is not a request.
func TestRequestsAreDeduplicatedBoundedAndCheckedBeforeACardExists(t *testing.T) {
	r := askRig(t, time.Minute, "web")
	ctx := context.Background()
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		r.create(api.VolumeRequest{Name: api.Name(n), Kind: api.VolumeConfig})
	}
	r.agentReady("web")
	var wg sync.WaitGroup
	results := make(chan string, 16)
	run := func(args ...string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _, errb := r.cmd("web", args...)
			results <- strings.TrimSpace(strings.Join(append([]string{string(rune('0' + code))}, errb), " "))
		}()
	}
	run("mount", "a")
	run("mount", "a")
	got := r.waiting(1)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	eventually(t, "the second attempt is counted", func() string {
		if c := r.waiting(1)[0]; c.Attempts != 2 {
			return "attempts"
		}
		return ""
	})
	run("mount", "b")
	run("mount", "c")
	run("mount", "d")
	r.waiting(4)
	// A fifth is refused with a reason and a retry time; it makes no card.
	code, _, errb := r.cmd("web", "mount", "e")
	if code == 0 || !strings.Contains(errb, api.CodeVolumeRateLimited) {
		t.Fatalf("a fifth request: %d %q", code, errb)
	}
	// Nothing that is not a plain request becomes a card: a volume that is not there, a path in a system directory, a path with an
	// escape sequence in it.
	for _, args := range [][]string{{"mount", "nothere"}, {"mount", "a", "/etc/x"}, {"mount", "a", "/srv/\x1b[2Jx"}} {
		if code, _, _ := r.cmd("web", args...); code == 0 {
			t.Errorf("%v was taken", args)
		}
	}
	if n := len(r.waiting(4)); n != 4 {
		t.Fatalf("%d cards", n)
	}
	// Answering lets every waiting attempt of the card go, in one answer.
	for _, c := range r.waiting(4) {
		if _, err := r.s.Decide(ctx, "shop", c.ID, api.VolumeAskDecision{Decision: "deny"}, "web"); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	close(results)
	n := 0
	for res := range results {
		n++
		if !strings.Contains(res, api.CodeVolumeDenied) {
			t.Errorf("an attempt was not refused as denied: %q", res)
		}
	}
	if n != 5 {
		t.Fatalf("%d attempts ended", n)
	}
}

// With the setting off (the default) a non-member is refused as before, and no card exists.
func TestWithoutTheSettingANonMemberIsRefusedAndThereIsNoCard(t *testing.T) {
	r := newRig(t, "web")
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig})
	// (A machine that is a member of nothing has no session with the daemon at all while the setting is off; this one is a member of another.)
	r.create(api.VolumeRequest{Name: "mine", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	r.agentReady("web")
	code, _, errb := r.cmd("web", "mount", "app")
	if code == 0 || !strings.Contains(errb, api.CodeVolumeNotMember) || len(r.s.Requests("shop")) != 0 {
		t.Fatalf("%d %q %+v", code, errb, r.s.Requests("shop"))
	}
	if set := r.s.Settings(); set.AskNonMembers {
		t.Errorf("%+v", set)
	}
}

// The requests are in the overview (the state stream's `volumes` event), with the settings.
func TestRequestsAndSettingsAreInTheOverview(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.AskNonMembers, o.AskHold, o.MaxTotalBytes = true, time.Minute, 10<<30 }, "web")
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig})
	r.create(api.VolumeRequest{Name: "data", SizeBytes: 2 << 30})
	r.agentReady("web")
	a := r.ask("web", "mount", "app")
	c := r.waiting(1)[0]
	ov := r.s.Overview(context.Background())
	if len(ov.Requests) != 1 || ov.Requests[0].ID != c.ID || !ov.Settings.AskNonMembers || ov.Settings.MaxTotalBytes != 10<<30 || ov.Settings.TotalBytes != 2<<30 {
		t.Fatalf("%+v", ov)
	}
	r.s.Decide(context.Background(), "shop", c.ID, api.VolumeAskDecision{Decision: "deny"}, "web")
	a.wait(t)
}

// volumes.max_total_bytes: what would go over is refused naming the size, in every way a size is set.
func TestTheCapOnTheSizesOfSharedVolumes(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.MaxTotalBytes = 3 << 30 }, "web")
	ctx := context.Background()
	field := func(err error) string {
		var ee *engine.Error
		if !errors.As(err, &ee) || len(ee.Fields) == 0 {
			return "<" + errString(err) + ">"
		}
		return ee.Fields[0].Pointer + ": " + ee.Fields[0].Reason
	}
	r.create(api.VolumeRequest{Name: "a", SizeBytes: 2 << 30})
	// 2 + 2 > 3
	_, err := r.s.Create(ctx, "shop", api.VolumeRequest{Name: "b", SizeBytes: 2 << 30}, "person")
	if f := field(err); !strings.HasPrefix(f, "/size_bytes:") || !strings.Contains(f, "volumes.max_total_bytes") || !strings.Contains(f, "3 GiB") {
		t.Fatalf("create over the cap: %s", f)
	}
	// The default size (1 GiB) fits exactly; a config volume has no size to count.
	r.create(api.VolumeRequest{Name: "c"})
	r.create(api.VolumeRequest{Name: "cfg", Kind: api.VolumeConfig})
	if set := r.s.Settings(); set.TotalBytes != 3<<30 || set.MaxTotalBytes != 3<<30 {
		t.Fatalf("%+v", set)
	}
	if _, err := r.s.Create(ctx, "shop", api.VolumeRequest{Name: "d"}, "person"); !strings.HasPrefix(field(err), "/size_bytes:") {
		t.Fatalf("the default size over the cap: %v", err)
	}
	// Growing is checked, shrinking never is, and the delta only counts.
	if _, err := r.s.Patch(ctx, "shop", "a", api.VolumePatch{SizeBytes: 3 << 30}, "person"); !strings.HasPrefix(field(err), "/size_bytes:") {
		t.Fatalf("growing over the cap: %v", err)
	}
	if _, err := r.s.Patch(ctx, "shop", "a", api.VolumePatch{SizeBytes: 1 << 30}, "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Patch(ctx, "shop", "c", api.VolumePatch{SizeBytes: 2 << 30}, "person"); err != nil {
		t.Fatalf("growing within the cap: %v", err)
	}
	// A spec is checked before it is accepted, each size named.
	errs := r.s.CheckSpec("shop", []api.VolumeSpec{{Name: "fits", SizeBytes: 1 << 20}, {Name: "huge", SizeBytes: 5 << 30}, {Name: "cfg2", Kind: api.VolumeConfig}})
	// The cap is full (1 + 2 GiB of 3): even 1 MiB more is over it, and a config volume has no size to count.
	if len(errs) != 2 || errs[0].Pointer != "/volumes/0/size_bytes" || errs[1].Pointer != "/volumes/1/size_bytes" || !strings.Contains(errs[1].Reason, "volumes.max_total_bytes") {
		t.Fatalf("%+v", errs)
	}
	if _, err := r.s.Patch(ctx, "shop", "c", api.VolumePatch{SizeBytes: 1 << 30}, "person"); err != nil {
		t.Fatal(err)
	}
	if errs := r.s.CheckSpec("shop", []api.VolumeSpec{{Name: "fits", SizeBytes: 1 << 30}}); len(errs) != 0 {
		t.Fatalf("a spec that fits: %+v", errs)
	}
	// Lowering the limit removes nothing; the volumes stay and nothing new fits.
	r2 := newRigWith(t, nil, "web")
	r2.create(api.VolumeRequest{Name: "big", SizeBytes: 5 << 30})
	if set := r2.s.Settings(); set.MaxTotalBytes != 0 || set.TotalBytes != 5<<30 {
		t.Fatalf("no limit: %+v", set)
	}
}

func errString(err error) string {
	if err == nil {
		return "no error"
	}
	return err.Error()
}
