package provision_test

import (
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

func TestMachineShowsItsWindowsLicense(t *testing.T) {
	e := newEnvAt(t, provision.Socket, "", func(*provision.Deps) {})
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", map[string]any{"machines": []string{"web"}}))
	if m := e.do("GET", "/environments/shop/machines/web", nil).meta(); m["windows_license"] != nil {
		t.Fatalf("a machine that says nothing has %v", m["windows_license"])
	}
	days := 12
	e.fake.SetWindowsLicense("shop", "web", api.WindowsLicense{Edition: "ServerStandardEval", Evaluation: true, Server: true, DaysLeft: &days})
	l, _ := e.do("GET", "/environments/shop/machines/web", nil).meta()["windows_license"].(map[string]any)
	if l == nil || l["edition"] != "ServerStandardEval" || l["evaluation"] != true || l["server"] != true || l["days_left"] != float64(12) {
		t.Fatalf("%v", l)
	}
}
