//go:build !windows

package desktop

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDesktopRefusesRoot(t *testing.T) {
	old := geteuid
	geteuid = func() int { return 0 }
	defer func() { geteuid = old }()
	if err := Run(context.Background(), Options{RuntimeDir: t.TempDir()}); !errors.Is(err, ErrRoot) {
		t.Fatalf("Run as root: %v", err)
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"-runtime-dir", t.TempDir()}, &errb); code != 4 {
		t.Fatalf("Main as root exits %d: %s", code, errb.String())
	}
	if code := AppsMain(nil, &out, &errb); code == 0 || out.Len() != 0 {
		t.Fatalf("apps as root: %d %q", code, out.String())
	}
}

func TestEmptyNoticeSaysWhatToDo(t *testing.T) {
	lines := EmptyNotice("/run/wei-desktop/1000", "wayland-0", 3, []string{"en_US", "en"}, nil)
	if len(lines) < 3 || lines[0] == "" {
		t.Fatalf("%q", lines)
	}
	joined := ""
	for _, l := range lines {
		joined += l + "\n"
	}
	for _, want := range []string{"no programs running", "wayland-0"} {
		if !bytes.Contains([]byte(joined), []byte(want)) {
			t.Errorf("notice lacks %q:\n%s", want, joined)
		}
	}
}

func TestEmptyNoticeJapanese(t *testing.T) {
	ja := EmptyNotice("/run/x/1000", "wayland-0", 0, []string{"ja_JP.UTF-8", "ja"}, nil)
	if len(ja) < 3 || !bytes.Contains([]byte(ja[0]), []byte("プログラム")) {
		t.Fatalf("%q", ja)
	}
	// the first locale that is not C decides; C and POSIX are skipped
	if en := EmptyNotice("/run/x/1000", "wayland-0", 0, []string{"C", "en"}, nil); !bytes.Contains([]byte(en[0]), []byte("This desktop")) {
		t.Fatalf("%q", en)
	}
	if en := EmptyNotice("/run/x/1000", "wayland-0", 0, []string{"de_DE", "ja"}, nil); !bytes.Contains([]byte(en[0]), []byte("This desktop")) {
		t.Fatalf("%q", en)
	}
}

func TestEmptyNoticeSaysWhenDBusIsMissing(t *testing.T) {
	for _, langs := range [][]string{{"en"}, {"ja_JP"}} {
		with := strings.Join(EmptyNotice("/run/x/1000", "wayland-0", 1, langs, []string{"dbus"}), "\n")
		without := strings.Join(EmptyNotice("/run/x/1000", "wayland-0", 1, langs, nil), "\n")
		if !strings.Contains(with, "D-Bus") || strings.Contains(without, "D-Bus") {
			t.Errorf("%v: with:\n%s\nwithout:\n%s", langs, with, without)
		}
		if !strings.Contains(with, "WAYLAND_DISPLAY=/run/x/1000/wayland-0 ") {
			t.Errorf("the notice must show the absolute socket:\n%s", with)
		}
	}
}

func TestProgramsAndShellsGetTheSameVariables(t *testing.T) {
	sock := "/run/wei-desktop/1000/wayland-0"
	bus := "unix:path=/run/wei-desktop/1000/bus"
	prog := map[string]string{}
	for _, kv := range ProgramEnv(EnvConfig{Home: "/home/u", User: "u", RuntimeDir: "/run/wei-desktop/1000", Display: "wayland-0", DBusAddress: bus, Parent: []string{"DISPLAY=:0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/other"}}) {
		k, v, _ := strings.Cut(kv, "=")
		prog[k] = v
	}
	for _, kv := range ShellEnv(sock, bus) {
		if prog[kv[0]] != kv[1] {
			t.Errorf("%s: programs have %q, shells %q", kv[0], prog[kv[0]], kv[1])
		}
	}
	// The desktop's sound server is named by an absolute path next to the Wayland socket, so that a terminal whose XDG_RUNTIME_DIR is
	// another directory finds it too.
	if want := "unix:/run/wei-desktop/1000/pulse/native"; prog["PULSE_SERVER"] != want {
		t.Errorf("PULSE_SERVER = %q, want %q", prog["PULSE_SERVER"], want)
	}
	if prog["WAYLAND_DISPLAY"] != sock || prog["DBUS_SESSION_BUS_ADDRESS"] != bus {
		t.Fatalf("%v", prog)
	}
	if _, ok := prog["DISPLAY"]; ok {
		t.Fatal("there is no X")
	}
	for _, kv := range ShellEnv(sock, "") {
		if kv[0] == "DBUS_SESSION_BUS_ADDRESS" {
			t.Fatal("a bus that does not exist is not announced")
		}
	}
}
