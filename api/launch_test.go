package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func decodeSpec(t *testing.T, s obj) (*EnvironmentSpec, FieldErrors) {
	t.Helper()
	return DecodeEnvironmentSpec(mustJSON(t, s), SpecOptions{})
}

func projectless() obj {
	return obj{"machines": []any{obj{"name": "web", "box": "debian"}}}
}

func TestSpecWithoutProjectOrOwner(t *testing.T) {
	spec, errs := decodeSpec(t, projectless())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if spec.ProjectPath != "" {
		t.Fatalf("project path %q", spec.ProjectPath)
	}
	// An absent owner is a regular user, never root.
	if spec.Owner != (Owner{UID: 1000, GID: 1000}) || spec.Owner == (Owner{}) {
		t.Fatalf("owner %+v", spec.Owner)
	}
}

func TestExplicitRootOwnerStaysRoot(t *testing.T) {
	s := projectless()
	s["owner"] = obj{"uid": 0, "gid": 0}
	spec, errs := decodeSpec(t, s)
	if len(errs) > 0 || spec.Owner != (Owner{}) {
		t.Fatalf("%+v %v", spec, errs)
	}
}

func TestSyncedFoldersNeedProjectAndOwner(t *testing.T) {
	folders := []any{obj{"host": "/home/u/shop", "guest": "/vagrant"}}
	mk := func(project, owner bool) obj {
		s := projectless()
		machine(s, 0)["synced_folders"] = folders
		if project {
			s["project_path"] = "/home/u/shop"
		}
		if owner {
			s["owner"] = obj{"uid": 1000, "gid": 1000}
		}
		return s
	}
	if _, errs := decodeSpec(t, mk(true, true)); len(errs) > 0 {
		t.Fatal(errs)
	}
	_, errs := decodeSpec(t, mk(false, true))
	if !hasError(errs, "/project_path", "synced_folders") || hasError(errs, "/owner", "") {
		t.Fatalf("%v", errs)
	}
	_, errs = decodeSpec(t, mk(true, false))
	if !hasError(errs, "/owner", "synced_folders") || hasError(errs, "/project_path", "") {
		t.Fatalf("%v", errs)
	}
	_, errs = decodeSpec(t, mk(false, false))
	if !hasError(errs, "/project_path", "") || !hasError(errs, "/owner", "") {
		t.Fatalf("%v", errs)
	}
	// An explicit empty path is not "absent": it is not a path.
	s := mk(true, true)
	s["project_path"] = ""
	if _, errs := decodeSpec(t, s); len(errs) == 0 {
		t.Fatal("an empty project_path was accepted")
	}
}

func TestSpecMarshalOmitsEmptyProjectAndKeepsOwner(t *testing.T) {
	spec, _ := decodeSpec(t, projectless())
	b, _ := json.Marshal(spec)
	if strings.Contains(string(b), "project_path") {
		t.Fatalf("%s", b)
	}
	if !strings.Contains(string(b), `"owner":{"uid":1000,"gid":1000}`) {
		t.Fatalf("%s", b)
	}
	// What was marshalled validates, and survives a stored-spec reload.
	if errs := ValidateSpec(*spec, SpecOptions{}); len(errs) > 0 {
		t.Fatal(errs)
	}
	var back EnvironmentSpec
	if err := json.Unmarshal(b, &back); err != nil || back.Owner != spec.Owner {
		t.Fatalf("%+v %v", back, err)
	}
}

func TestOldStoredSpecStillLoads(t *testing.T) {
	old := `{"project_path":"/home/u/shop","owner":{"uid":0,"gid":0},"machines":[{"name":"web","box":"debian"}]}`
	var s EnvironmentSpec
	if err := json.Unmarshal([]byte(old), &s); err != nil {
		t.Fatal(err)
	}
	if s.ProjectPath != "/home/u/shop" || s.Owner != (Owner{}) {
		t.Fatalf("%+v", s)
	}
}

func launchBody(t *testing.T, fn func(o obj)) []byte {
	t.Helper()
	o := obj{"name": "scratch"}
	if fn != nil {
		fn(o)
	}
	return mustJSON(t, o)
}

func TestBoxLaunchDecoding(t *testing.T) {
	l, errs := DecodeBoxLaunch(launchBody(t, func(o obj) {
		o["cpus"], o["memory_mib"], o["disk_gib"] = 2, 2048, 20
		o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 8080}}
	}), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if l.Name != "scratch" || l.CPUs != 2 || l.MemoryMiB != 2048 || l.DiskGiB != 20 || len(l.ForwardedPorts) != 1 {
		t.Fatalf("%+v", l)
	}
	if l.ForwardedPorts[0].Protocol != ProtocolTCP || l.ForwardedPorts[0].Type != NetForwardedPort {
		t.Fatalf("%+v", l.ForwardedPorts[0])
	}
}

// The plugins of a launch decode as the enable call's fields do, and scope the machines to the one the launch makes.
func TestBoxLaunchPlugins(t *testing.T) {
	l, errs := DecodeBoxLaunch(launchBody(t, func(o obj) {
		o["plugins"] = []any{
			obj{"name": "certs", "accept": "abc"},
			obj{"name": "pgbackup", "accept": "def", "package": strings.Repeat("a", 64), "machines": obj{"all": false, "names": []any{"scratch"}}},
			obj{"name": "other", "accept": "ghi", "package": strings.Repeat("b", 64), "machines": obj{"all": true, "names": []any{}}},
		}
	}), SpecOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if len(l.Plugins) != 3 || l.Plugins[0].Name != "certs" || l.Plugins[0].Machines != nil || l.Plugins[1].Machines.Names[0] != "scratch" || !l.Plugins[2].Machines.All {
		t.Fatalf("%+v", l.Plugins)
	}
	req := l.Plugins[1].SetRequest()
	if !req.Enabled || req.Accept != "def" || req.Package != strings.Repeat("a", 64) || req.Machines == nil || req.Validate() != nil {
		t.Errorf("%+v", req)
	}
	// What the launch makes is the same with and without them: the plugins are not part of the machine.
	if spec := l.LaunchSpec(Box{Name: "box"}); len(spec.Machines) != 1 || len(spec.Plugins) != 0 {
		t.Errorf("%+v", spec)
	}
}

func TestBoxLaunchSpecComesFromTheBox(t *testing.T) {
	l, _ := DecodeBoxLaunch(launchBody(t, func(o obj) {
		o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 22, "host": 2222}}
	}), SpecOptions{})
	for _, b := range []Box{
		{Name: "images:debian/13/cloud", Type: MachineContainer},
		{Name: "images:debian/13/cloud", Type: MachineVM, Version: "20260101"},
		{Name: "team/web", Type: MachineVM, Version: "1.0"},
	} {
		spec := l.LaunchSpec(b)
		m := spec.Machines[0]
		if len(spec.Machines) != 1 || m.Name != "scratch" || m.Box != b.Name || m.Type != b.Type || m.BoxVersion != b.Version {
			t.Fatalf("%+v from %+v", m, b)
		}
		if spec.ProjectPath != "" || spec.Owner != DefaultOwner || len(m.SyncedFolders) != 0 {
			t.Fatalf("%+v", spec)
		}
		if errs := ValidateSpec(spec, SpecOptions{}); len(errs) > 0 {
			t.Fatal(errs)
		}
	}
}

func TestBoxLaunchErrors(t *testing.T) {
	opts := SpecOptions{ForwardAddress: "127.0.0.1", ReservedPorts: []HostPort{{IP: "127.0.0.1", Port: 8460}}}
	for name, tc := range map[string]struct {
		fn      func(o obj)
		pointer string
	}{
		"bad name":      {func(o obj) { o["name"] = "has space" }, "/name"},
		"no name":       {func(o obj) { delete(o, "name") }, "/name"},
		"cpus":          {func(o obj) { o["cpus"] = 0 }, "/cpus"},
		"memory":        {func(o obj) { o["memory_mib"] = 1 }, "/memory_mib"},
		"disk":          {func(o obj) { o["disk_gib"] = -1 }, "/disk_gib"},
		"unknown field": {func(o obj) { o["image"] = "x" }, "/image"},
		"port type":     {func(o obj) { o["forwarded_ports"] = []any{obj{"guest": 80, "host": 80}} }, "/forwarded_ports/0/type"},
		"port range":    {func(o obj) { o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 0, "host": 80}} }, "/forwarded_ports/0/guest"},
		"duplicate guest": {func(o obj) {
			o["forwarded_ports"] = []any{
				obj{"type": "forwarded_port", "guest": 80, "host": 8080},
				obj{"type": "forwarded_port", "guest": 80, "host": 8081},
			}
		}, "/forwarded_ports/1/guest"},
		"duplicate host": {func(o obj) {
			o["forwarded_ports"] = []any{
				obj{"type": "forwarded_port", "guest": 80, "host": 8080},
				obj{"type": "forwarded_port", "guest": 81, "host": 8080},
			}
		}, "/forwarded_ports/1/host"},
		"reserved port": {func(o obj) {
			o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 8460}}
		}, "/forwarded_ports/0/host"},
		"bad host ip": {func(o obj) {
			o["forwarded_ports"] = []any{obj{"type": "forwarded_port", "guest": 80, "host": 80, "host_ip": "nope"}}
		}, "/forwarded_ports/0/host_ip"},
		"plugin without a hash": {func(o obj) { o["plugins"] = []any{obj{"name": "certs"}} }, "/plugins/0/accept"},
		"plugin without a name": {func(o obj) { o["plugins"] = []any{obj{"accept": "h"}} }, "/plugins/0/name"},
		"plugin name":           {func(o obj) { o["plugins"] = []any{obj{"name": "Certs", "accept": "h"}} }, "/plugins/0/name"},
		"plugin unknown field":  {func(o obj) { o["plugins"] = []any{obj{"name": "certs", "accept": "h", "config": obj{}}} }, "/plugins/0/config"},
		"plugin digest":         {func(o obj) { o["plugins"] = []any{obj{"name": "certs", "accept": "h", "package": "abc"}} }, "/plugins/0/package"},
		"plugin listed twice": {func(o obj) {
			o["plugins"] = []any{obj{"name": "certs", "accept": "h"}, obj{"name": "certs", "accept": "h"}}
		}, "/plugins/1/name"},
		"plugins not a list": {func(o obj) { o["plugins"] = obj{"name": "certs"} }, "/plugins"},
		"too many plugins": {func(o obj) {
			var l []any
			for i := range 9 {
				l = append(l, obj{"name": fmt.Sprintf("p%d", i), "accept": "h"})
			}
			o["plugins"] = l
		}, "/plugins"},
		"scope says nothing": {func(o obj) {
			o["plugins"] = []any{obj{"name": "p", "accept": "h", "machines": obj{"all": false, "names": []any{}}}}
		}, "/plugins/0/machines"},
		"scope of all and names": {func(o obj) {
			o["plugins"] = []any{obj{"name": "p", "accept": "h", "machines": obj{"all": true, "names": []any{"x"}}}}
		}, "/plugins/0/machines/names"},
		"scope names a machine the launch does not make": {func(o obj) {
			o["plugins"] = []any{obj{"name": "p", "accept": "h", "machines": obj{"all": false, "names": []any{"scratch", "other"}}}}
		}, "/plugins/0/machines/names/1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := DecodeBoxLaunch(launchBody(t, tc.fn), opts)
			if !hasError(errs, tc.pointer, "") {
				t.Fatalf("want an error at %s, got %v", tc.pointer, errs)
			}
		})
	}
	if _, errs := DecodeBoxLaunch([]byte(`[]`), opts); len(errs) == 0 {
		t.Fatal("array accepted")
	}
	if _, errs := DecodeBoxLaunch(nil, opts); len(errs) == 0 {
		t.Fatal("empty body accepted")
	}
}
