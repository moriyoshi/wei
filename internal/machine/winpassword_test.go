package machine

import (
	"strings"
	"testing"
)

func TestWindowsPasswordMeetsTheRules(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		pw, err := NewWindowsPassword("vagrant")
		if err != nil {
			t.Fatal(err)
		}
		if len(pw) != winPasswordLength || !WindowsPasswordOK(pw, "vagrant") {
			t.Fatalf("a password of length %d breaks a rule", len(pw))
		}
		if strings.ContainsAny(pw, "0O1lIoyzYZ_,-`~^'\"\\|@#$%&*()[]{}<>/?;:=+ ") {
			t.Fatalf("a character that is hard to type or to read in %d characters", len(pw))
		}
		if !TypeableWindowsPassword(pw) {
			t.Fatal("not typeable")
		}
		if strings.ContainsAny(pw[:1]+pw[len(pw)-1:], winPasswordSymbols) {
			t.Fatal("a symbol at an end")
		}
		if seen[pw] {
			t.Fatal("the same password twice")
		}
		seen[pw] = true
	}
}

func TestWindowsPasswordRefusesTheUsersName(t *testing.T) {
	if WindowsPasswordOK("xxVAGxxxxAb2.xxxx", "vagrant") {
		t.Fatal("three characters of the name")
	}
	if !WindowsPasswordOK("Ab2.xxxxxxx", "vagrant") {
		t.Fatal("refused a fine password")
	}
	if WindowsPasswordOK("Abcdefgh1234", "vagrant") {
		t.Fatal("no symbol")
	}
}
