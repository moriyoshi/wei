package incus

import "testing"

func TestExceptQueryExcludesByName(t *testing.T) {
	if got := ExceptQuery(nil); got != "/1.0/instances?recursion=2" {
		t.Errorf("%q", got)
	}
	want := "/1.0/instances?filter=name+ne+win-a+and+name+ne+win-b&recursion=2"
	if got := ExceptQuery([]string{"win-a", "win-b"}); got != want {
		t.Errorf("%q", got)
	}
}
