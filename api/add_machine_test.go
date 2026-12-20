package api

import "testing"

func addBody(t *testing.T, fn func(o obj)) []byte {
	t.Helper()
	o := obj{"box": "0123456789ab", "name": "second"}
	if fn != nil {
		fn(o)
	}
	return mustJSON(t, o)
}

func TestMachineAddDecoding(t *testing.T) {
	a, errs := DecodeMachineAdd(addBody(t, func(o obj) {
		o["cpus"], o["memory_mib"], o["disk_gib"] = 2, 2048, 20
		o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 8080}}
		o["parameters"] = obj{"database": "shop"}
		o["plugin_machines"] = []any{"tracer"}
	}), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if a.Box != "0123456789ab" || a.Name != "second" || a.CPUs != 2 || len(a.PluginMachines) != 1 || a.ForwardedPorts[0].Type != NetForwardedPort {
		t.Fatalf("%+v", a)
	}
	// The machine is the launch's machine for the box: its name, type and version come from the box.
	m := a.MachineSpec(Box{Name: "team/web", Type: MachineVM, Version: "2"})
	if m.Name != "second" || m.Box != "team/web" || m.Type != MachineVM || m.BoxVersion != "2" || m.CPUs != 2 || m.Parameters["database"] != "shop" || len(m.Networks) != 1 {
		t.Fatalf("%+v", m)
	}
}

func TestMachineAddErrors(t *testing.T) {
	opts := SpecOptions{ForwardAddress: "127.0.0.1", ReservedPorts: []HostPort{{IP: "127.0.0.1", Port: 8460}}}
	for name, tc := range map[string]struct {
		fn      func(o obj)
		pointer string
	}{
		"no box":             {func(o obj) { delete(o, "box") }, "/box"},
		"box is not an id":   {func(o obj) { o["box"] = "debian" }, "/box"},
		"bad name":           {func(o obj) { o["name"] = "has space" }, "/name"},
		"no name":            {func(o obj) { delete(o, "name") }, "/name"},
		"a plugin's name":    {func(o obj) { o["name"] = "certs" }, "/name"},
		"cpus":               {func(o obj) { o["cpus"] = 0 }, "/cpus"},
		"memory":             {func(o obj) { o["memory_mib"] = 1 }, "/memory_mib"},
		"unknown field":      {func(o obj) { o["image"] = "x" }, "/image"},
		"a launch's plugins": {func(o obj) { o["plugins"] = []any{} }, "/plugins"},
		"reserved port": {func(o obj) {
			o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 8460}}
		}, "/forwarded_ports/0/host"},
		"duplicate guest": {func(o obj) {
			o["forwarded_ports"] = []any{
				obj{"type": "forwarded_port", "guest": 80, "host": 8080},
				obj{"type": "forwarded_port", "guest": 80, "host": 8081},
			}
		}, "/forwarded_ports/1/guest"},
		"parameter name":        {func(o obj) { o["parameters"] = obj{"Bad": "x"} }, "/parameters/Bad"},
		"plugin name":           {func(o obj) { o["plugin_machines"] = []any{"Not A Name"} }, "/plugin_machines/0"},
		"plugin listed twice":   {func(o obj) { o["plugin_machines"] = []any{"a", "a"} }, "/plugin_machines/1"},
		"plugins not a list":    {func(o obj) { o["plugin_machines"] = "a" }, "/plugin_machines"},
		"too many plugin names": {func(o obj) { o["plugin_machines"] = []any{"a", "b", "c", "d", "e", "f", "g", "h", "i"} }, "/plugin_machines"},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := DecodeMachineAdd(addBody(t, tc.fn), opts)
			if !hasError(errs, tc.pointer, "") {
				t.Fatalf("want an error at %s, got %v", tc.pointer, errs)
			}
		})
	}
	if _, errs := DecodeMachineAdd(nil, opts); len(errs) == 0 {
		t.Fatal("empty body accepted")
	}
}
