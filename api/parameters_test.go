package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func specWith(t *testing.T, params string) (*EnvironmentSpec, FieldErrors) {
	t.Helper()
	body := `{"owner":{"uid":1000,"gid":1000},"machines":[{"name":"db","box":"wei/postgres","parameters":` + params + `}]}`
	return DecodeEnvironmentSpec([]byte(body), SpecOptions{})
}

// MachineSpec.Parameters: a name is a parameter name, a value is at most 5464 characters (a 4 KiB file in base64), at most 17 answers.
func TestMachineParametersAreChecked(t *testing.T) {
	if s, errs := specWith(t, `{"database":"shop","user":"web"}`); len(errs) > 0 || s.Machines[0].Parameters["database"] != "shop" {
		t.Fatalf("%v", errs)
	}
	long := strings.Repeat("a", MaxParameterValue)
	if _, errs := specWith(t, fmt.Sprintf(`{"cert":%q}`, long)); len(errs) > 0 {
		t.Fatalf("5464 characters are the most and are fine: %v", errs)
	}
	for name, c := range map[string]struct{ body, pointer string }{
		"a value that is too long": {fmt.Sprintf(`{"cert":%q}`, long+"a"), "/machines/0/parameters/cert"},
		"a bad name":               {`{"Database":"x"}`, "/machines/0/parameters"},
		"a name that is too long":  {fmt.Sprintf(`{%q:"x"}`, strings.Repeat("a", 33)), "/machines/0/parameters"},
	} {
		_, errs := specWith(t, c.body)
		found := false
		for _, e := range errs {
			found = found || strings.HasPrefix(e.Pointer, c.pointer)
		}
		if !found {
			t.Errorf("%s: want %s, got %v", name, c.pointer, errs)
		}
	}
	var b strings.Builder
	b.WriteString("{")
	for i := 0; i < MaxParameters+1; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"p%d":"x"`, i)
	}
	b.WriteString("}")
	if _, errs := specWith(t, b.String()); len(errs) == 0 || errs[0].Pointer != "/machines/0/parameters" {
		t.Fatalf("%v", errs)
	}
	// The old name of the field is refused as an unknown field.
	if _, errs := DecodeEnvironmentSpec([]byte(`{"owner":{"uid":1000,"gid":1000},"machines":[{"name":"db","box":"wei/postgres","service_options":{"a":"b"}}]}`), SpecOptions{}); len(errs) == 0 {
		t.Fatal("service_options is taken")
	}
}

func TestAReadOfTheSpecHidesThePassword(t *testing.T) {
	s, errs := specWith(t, `{"database":"shop","password":"dev-password-1"}`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	r := s.Redacted()
	if r.Machines[0].Parameters["password"] != RedactedValue || r.Machines[0].Parameters["database"] != "shop" {
		t.Fatalf("%v", r.Machines[0].Parameters)
	}
	if s.Machines[0].Parameters["password"] != "dev-password-1" {
		t.Fatal("the stored spec was changed")
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "dev-password") {
		t.Fatal("the password is in the read")
	}
}

func TestALaunchTakesParameters(t *testing.T) {
	l, errs := DecodeBoxLaunch([]byte(`{"name":"db1","parameters":{"database":"shop"}}`), SpecOptions{})
	if len(errs) > 0 || l.Parameters["database"] != "shop" {
		t.Fatalf("%v", errs)
	}
	spec := l.LaunchSpec(Box{Name: "wei/postgres", Type: MachineContainer})
	if spec.Machines[0].Parameters["database"] != "shop" {
		t.Fatalf("%+v", spec.Machines[0])
	}
	_, errs = DecodeBoxLaunch([]byte(`{"name":"db1","parameters":{"Bad":"shop"}}`), SpecOptions{})
	if len(errs) == 0 || !strings.HasPrefix(errs[0].Pointer, "/parameters") {
		t.Fatalf("a launch's problem is at its own field: %v", errs)
	}
}
