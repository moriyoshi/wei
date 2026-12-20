package api

import "testing"

// egress.bytes_per_second of a machine's spec: a number in range, for a machine that is isolated and has a way out; the
// refusals name the field.
func TestEgressBytesPerSecondIsRefusedNamingTheField(t *testing.T) {
	decode := func(egress any) FieldErrors {
		_, errs := DecodeEnvironmentSpec(edit(t, func(s obj) {
			m := machine(s, 0)
			m["egress"] = egress
			m["networks"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 8080}}
		}), SpecOptions{})
		return errs
	}
	for _, e := range []obj{
		{"isolation": "peers", "bytes_per_second": 1024},
		{"isolation": "alone", "via": "proxy", "bytes_per_second": 5_000_000},
		{"isolation": "peers", "via": "transparent", "bytes_per_second": 1 << 40},
	} {
		if errs := decode(e); len(errs) != 0 {
			t.Errorf("%v: %v", e, errs)
		}
	}
	for name, c := range map[string]struct {
		egress obj
		want   string
	}{
		"below a kilobyte":    {obj{"isolation": "peers", "bytes_per_second": 100}, "at least 1024"},
		"above a tebibyte":    {obj{"isolation": "peers", "bytes_per_second": (1 << 40) + 1}, "at most"},
		"negative":            {obj{"isolation": "peers", "bytes_per_second": -5}, "at least"},
		"not a number":        {obj{"isolation": "peers", "bytes_per_second": "fast"}, "integer"},
		"not isolated":        {obj{"bytes_per_second": 5000}, "needs isolation"},
		"isolation none":      {obj{"isolation": "none", "bytes_per_second": 5000}, "needs isolation"},
		"with no way out":     {obj{"isolation": "alone", "via": "none", "bytes_per_second": 5000}, "via is none"},
		"peers with no route": {obj{"isolation": "peers", "via": "none", "bytes_per_second": 5000}, "via is none"},
	} {
		if errs := decode(c.egress); !hasError(errs, "/machines/0/egress/bytes_per_second", c.want) {
			t.Errorf("%s: %v", name, errs)
		}
	}
}
