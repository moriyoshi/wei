package guest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// fakeSignIn is a Windows machine's account and Winlogon, in memory.
type fakeSignIn struct {
	password  string // the account's password now
	initial   bool
	autoOn    bool
	secret    string
	checkErr  error
	setCalls  int
	disableOn int
}

func (f *fakeSignIn) PasswordIs(_, pw string) (bool, error) { return pw == f.password, f.checkErr }
func (f *fakeSignIn) SetPassword(_, pw string) error        { f.password = pw; f.setCalls++; return nil }
func (f *fakeSignIn) Enable(_, pw string) error             { f.autoOn, f.secret = true, pw; return nil }
func (f *fakeSignIn) Disable() error                        { f.autoOn, f.secret = false, ""; f.disableOn++; return nil }
func (f *fakeSignIn) Forget(string) error                   { f.password, f.initial = "random-again", true; return nil }
func (f *fakeSignIn) Initial(string) bool                   { return f.initial }
func (f *fakeSignIn) MarkSet(string)                        { f.initial = false }

func TestSignInSetsTheFirstPasswordOfAnAccountItMade(t *testing.T) {
	f := &fakeSignIn{password: "random-forgotten", initial: true}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P1-new"})
	if err != nil || st.State != api.SignInOn || !st.PasswordIsSet {
		t.Fatalf("%+v %v", st, err)
	}
	if f.password != "P1-new" || !f.autoOn || f.secret != "P1-new" || f.initial {
		t.Fatalf("%+v", f)
	}
}

func TestSignInLeavesAChangedPasswordAlone(t *testing.T) {
	f := &fakeSignIn{password: "changed-by-a-person", autoOn: true, secret: "P1-new"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P1-new", Previous: "P1-new"})
	if err != nil || st.State != api.SignInChanged || st.PasswordIsSet {
		t.Fatalf("%+v %v", st, err)
	}
	if f.password != "changed-by-a-person" || f.setCalls != 0 {
		t.Fatal("the password was overwritten")
	}
	if f.autoOn || f.secret != "" {
		t.Fatal("a secret that no longer fits stayed")
	}
	if !strings.Contains(st.Detail, "changed in the machine") {
		t.Fatal(st.Detail)
	}
}

func TestSignInWithoutAnyKnownPasswordLeavesAnAccountAlone(t *testing.T) {
	f := &fakeSignIn{password: "someone's", autoOn: true, secret: "image's"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P1-new"})
	if err != nil || st.State != api.SignInChanged || f.password != "someone's" || f.setCalls != 0 {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
	if !f.autoOn || f.disableOn != 0 {
		t.Fatal("touched a sign-in that this program never set")
	}
}

func TestSignInResetTakesTheAccountBack(t *testing.T) {
	f := &fakeSignIn{password: "someone's"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P2-new", Previous: "P1-new", Reset: true})
	if err != nil || st.State != api.SignInOn || f.password != "P2-new" || f.secret != "P2-new" {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
}

func TestSignInTakesBackAnEarlierPasswordOfTheHostAfterARestore(t *testing.T) {
	f := &fakeSignIn{password: "P1-old"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P2-new", Previous: "P2-new", Earlier: []string{"P0-older", "P1-old"}})
	if err != nil || st.State != api.SignInOn || f.password != "P2-new" || f.secret != "P2-new" {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
	// A password that is none of the host's is a person's.
	f = &fakeSignIn{password: "someone's"}
	st, err = applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P2-new", Previous: "P2-new", Earlier: []string{"P1-old"}})
	if err != nil || st.State != api.SignInChanged || f.password != "someone's" {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
}

func TestSignInForgetMakesTheAccountPasswordUnknown(t *testing.T) {
	f := &fakeSignIn{password: "P1-new", autoOn: true, secret: "P1-new"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Forget: true})
	if err != nil || st.State != api.SignInOff || f.autoOn || f.secret != "" || f.password == "P1-new" || !f.initial {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
}

func TestSignInAgainWithTheSamePasswordSetsNothing(t *testing.T) {
	f := &fakeSignIn{password: "P1-new"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P1-new", Previous: "P1-new"})
	if err != nil || st.State != api.SignInOn || f.setCalls != 0 || !f.autoOn {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
}

func TestSignInThatCantTellDoesNotOverwrite(t *testing.T) {
	f := &fakeSignIn{password: "x", checkErr: errors.New("LogonUser: busy")}
	_, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant", Enable: true, Password: "P2-new", Previous: "P1-new"})
	if err == nil || f.setCalls != 0 {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestSignInOffRemovesTheSecretAndKeepsThePassword(t *testing.T) {
	f := &fakeSignIn{password: "P1-new", autoOn: true, secret: "P1-new"}
	st, err := applySignIn(context.Background(), f, api.SignInRequest{Name: "vagrant"})
	if err != nil || st.State != api.SignInOff || f.autoOn || f.secret != "" || f.password != "P1-new" {
		t.Fatalf("%+v %v %+v", st, err, f)
	}
}

func TestSignInRequestIsChecked(t *testing.T) {
	for name, r := range map[string]api.SignInRequest{
		"name":     {Name: "a/b", Enable: true, Password: "x"},
		"password": {Name: "vagrant", Enable: true},
		"enable":   {Name: "vagrant", Password: "x"},
	} {
		_, err := applySignIn(context.Background(), &fakeSignIn{}, r)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNoAnswerOrErrorOfSignInHoldsAPassword(t *testing.T) {
	f := &fakeSignIn{password: "changed", autoOn: true}
	for _, r := range []api.SignInRequest{
		{Name: "vagrant", Enable: true, Password: "SECRET-new", Previous: "SECRET-old"},
		{Name: "vagrant", Enable: true, Password: "SECRET-new"},
		{Name: "bad/name", Enable: true, Password: "SECRET-new"},
	} {
		st, err := applySignIn(context.Background(), f, r)
		out := ""
		if st != nil {
			out = st.Detail + st.State
		}
		if err != nil {
			out += err.Error()
		}
		if strings.Contains(out, "SECRET") {
			t.Fatalf("a password in %q", out)
		}
	}
}
