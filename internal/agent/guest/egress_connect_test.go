//go:build !windows

package guest

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

func TestConnectCommandCarriesStandardStreamsThroughTheProxy(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	r.answer = func(o api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		return api.EgressOpened{OK: true}, func(st *mux.Stream, br *bufio.Reader) {
			// a server that speaks first, as an SSH server does, then echoes in upper case until the client is done
			_, _ = st.Write([]byte("SSH-2.0-test\r\n"))
			b, _ := io.ReadAll(br)
			_, _ = st.Write(bytes.ToUpper(b))
			_ = st.CloseWrite()
		}
	}
	var out, errOut bytes.Buffer
	code := ProxyConnectMain([]string{"--proxy", r.addr, "git.example.org", "22"}, strings.NewReader("hello over ssh"), &out, &errOut, func(string) string { return "" })
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if out.String() != "SSH-2.0-test\r\nHELLO OVER SSH" {
		t.Errorf("standard output: %q", out.String())
	}
	if o := r.lastOpen(); o.Kind != "connect" || o.Host != "git.example.org" || o.Port != 22 {
		t.Errorf("the host was asked for %+v", o)
	}
	// An address, IPv6 included, with the brackets that ssh's %h does not have.
	out.Reset()
	if code := ProxyConnectMain([]string{"--proxy", r.addr, "2606:4700::1111", "22"}, strings.NewReader("x"), &out, &errOut, func(string) string { return "" }); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if o := r.lastOpen(); o.Port != 22 {
		t.Errorf("the host was asked for %+v", o)
	} else if tg, err := o.Check(); err != nil || tg.Host() != "2606:4700::1111" {
		t.Errorf("the host was asked for %+v", o)
	}
}

func TestConnectCommandSaysWhyTheHostRefused(t *testing.T) {
	r := newProxyRig(t)
	r.attach()
	r.answer = func(api.EgressOpen) (api.EgressOpened, func(*mux.Stream, *bufio.Reader)) {
		return api.EgressOpened{Code: "denied", Reason: "a rule of the project says no"}, nil
	}
	var out, errOut bytes.Buffer
	code := ProxyConnectMain([]string{"--proxy", r.addr, "git.example.org", "22"}, strings.NewReader(""), &out, &errOut, func(string) string { return "" })
	if code != 1 || out.Len() != 0 {
		t.Errorf("exit %d, output %q", code, out.String())
	}
	for _, want := range []string{"git.example.org:22", "403", "denied", "a rule of the project says no"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("the message lacks %q: %s", want, errOut.String())
		}
	}
	// With the proxy's own port from the environment (a loopback address), and with a proxy that is not there.
	errOut.Reset()
	code = ProxyConnectMain([]string{"git.example.org", "22"}, strings.NewReader(""), &out, &errOut, func(k string) string {
		if k == "https_proxy" {
			return "http://" + r.addr
		}
		return ""
	})
	if code != 1 || !strings.Contains(errOut.String(), "a rule of the project says no") {
		t.Errorf("the environment's proxy was not used: exit %d: %s", code, errOut.String())
	}
	errOut.Reset()
	if code := ProxyConnectMain([]string{"--proxy", "127.0.0.1:1", "git.example.org", "22"}, strings.NewReader(""), &out, &errOut, func(string) string { return "" }); code != 1 || !strings.Contains(errOut.String(), "not at 127.0.0.1:1") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
}

func TestConnectCommandTakesOnlyWhatItCanCarry(t *testing.T) {
	for name, args := range map[string][]string{
		"no arguments":       {},
		"one argument":       {"git.example.org"},
		"three arguments":    {"a.example", "22", "x"},
		"a port that is not": {"git.example.org", "ssh"},
	} {
		var out, errOut bytes.Buffer
		if code := ProxyConnectMain(args, strings.NewReader(""), &out, &errOut, func(string) string { return "" }); code != 2 {
			t.Errorf("%s: exit %d", name, code)
		}
	}
	for name, args := range map[string][]string{
		"port 0":         {"--proxy", "127.0.0.1:1", "git.example.org", "0"},
		"a bad name":     {"--proxy", "127.0.0.1:1", "a b.example", "22"},
		"a name with @":  {"--proxy", "127.0.0.1:1", "u@git.example.org", "22"},
		"a huge port":    {"--proxy", "127.0.0.1:1", "git.example.org", "70000"},
		"a newline name": {"--proxy", "127.0.0.1:1", "a\r\nb.example", "22"},
	} {
		var out, errOut bytes.Buffer
		if code := ProxyConnectMain(args, strings.NewReader(""), &out, &errOut, func(string) string { return "" }); code != 2 || strings.Contains(errOut.String(), "not at") {
			t.Errorf("%s: exit %d: %s", name, code, errOut.String())
		}
	}
}

func TestConnectCommandFindsTheAgentsProxyOnlyOnTheLoopback(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"nothing":                 {nil, "127.0.0.1:3128"},
		"the agent's own":         {map[string]string{"https_proxy": "http://127.0.0.1:3129"}, "127.0.0.1:3129"},
		"upper case":              {map[string]string{"HTTPS_PROXY": "http://127.0.0.1:3130/"}, "127.0.0.1:3130"},
		"localhost":               {map[string]string{"http_proxy": "http://localhost:4000"}, "localhost:4000"},
		"IPv6 loopback":           {map[string]string{"https_proxy": "http://[::1]:3131"}, "[::1]:3131"},
		"no scheme":               {map[string]string{"https_proxy": "127.0.0.1:3132"}, "127.0.0.1:3132"},
		"somebody else's proxy":   {map[string]string{"https_proxy": "http://proxy.corp.example:8080"}, "127.0.0.1:3128"},
		"an address of the lan":   {map[string]string{"https_proxy": "http://10.0.0.5:3128"}, "127.0.0.1:3128"},
		"the first that is ours":  {map[string]string{"https_proxy": "http://10.0.0.5:3128", "http_proxy": "http://127.0.0.1:3133"}, "127.0.0.1:3133"},
		"a loopback with no port": {map[string]string{"https_proxy": "http://127.0.0.1"}, "127.0.0.1:3128"},
	} {
		if got := proxyFromEnv(env(c.env)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
