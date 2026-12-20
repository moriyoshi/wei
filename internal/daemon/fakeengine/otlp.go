package fakeengine

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/engine/enginetest"
)

// OTLPDirEnv names a folder a scenario of the fake target drops requests in, as an application in a machine would send them to the guest
// agent's receiver (guest_otlp): "<id>.req", JSON {env, machine, signal ("logs", "traces" or "metrics"), json, body (base64: the bytes as sent, which
// may be anything)}. The fake engine takes each one (WriteOTLP: the request goes to the OTLP sink plugins unread, as the real engine's does) and says
// what came of it in "<id>.res" ("ok", or the error, such as the refusal of a connection nobody listens at).
const OTLPDirEnv = "WEI_FAKE_OTLP_DIR"

type otlpDrop struct {
	// Op is "" (an application's request to the guest agent), "obi_send" (OBI's export for the machine) or "obi_unsupported" (the machine can't run OBI: Reason) or "obi_installed" (Reason "no": the package wei-obi is not installed; anything else: it is).
	Op      string `json:"op"`
	Reason  string `json:"reason"`
	Env     string `json:"env"`
	Machine string `json:"machine"`
	Signal  string `json:"signal"`
	JSON    bool   `json:"json"`
	Body    string `json:"body"`
}

// pollOTLP serves the folder of OTLPDirEnv for as long as the process lives (the fake daemon's).
func pollOTLP(f *enginetest.Fake) {
	dir := os.Getenv(OTLPDirEnv)
	if dir == "" {
		return
	}
	go func() {
		for {
			names, _ := filepath.Glob(filepath.Join(dir, "*.req"))
			for _, n := range names {
				res := serveDrop(f, n)
				id := strings.TrimSuffix(n, ".req")
				_ = os.WriteFile(id+".res.tmp", []byte(res), 0o644)
				_ = os.Rename(id+".res.tmp", id+".res")
				_ = os.Remove(n)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()
}

func serveDrop(f *enginetest.Fake, name string) string {
	b, err := os.ReadFile(name)
	if err != nil {
		return err.Error()
	}
	var d otlpDrop
	if err := json.Unmarshal(b, &d); err != nil {
		return "the drop is not JSON: " + err.Error()
	}
	if d.Op == "obi_installed" {
		f.SetOBIInstalled(d.Reason != "no")
		return "ok"
	}
	if d.Op == "obi_unsupported" {
		if err := f.SetOBIUnsupported(d.Env, d.Machine, d.Reason); err != nil {
			return err.Error()
		}
		return "ok"
	}
	body, err := base64.StdEncoding.DecodeString(d.Body)
	if err != nil {
		return "body: " + err.Error()
	}
	sig, ok := map[string]byte{"logs": 'L', "traces": 'T', "metrics": 'M'}[d.Signal]
	if !ok {
		return "signal: logs, traces or metrics"
	}
	if d.Op == "obi_send" {
		if sig == 'L' {
			return "signal: traces or metrics (OBI exports no logs)"
		}
		if err := f.WriteOBI(d.Env, d.Machine, sig, d.JSON, body); err != nil {
			return err.Error()
		}
		return "ok"
	}
	if err := f.WriteOTLP(d.Env, d.Machine, sig, d.JSON, body); err != nil {
		return err.Error()
	}
	return "ok"
}
