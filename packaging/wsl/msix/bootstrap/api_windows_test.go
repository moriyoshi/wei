package main

import (
	"os"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// Exercise the real Windows SDK contracts without starting a deployment or app.
func TestDeploymentAPI(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := deploymentObjects(`C:\Program Files\wei setup #1\wei-dev.msix`, func(manager, uri, options *object) error {
		var enabled uint8
		if err := method[func(*object, *uint8) hr](options, 32)(options, &enabled).check("get_AllowUnsigned"); err != nil {
			return err
		}
		if enabled != 1 {
			t.Fatal("unsigned flag missing")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestActivationAPI(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		t.Fatal(err)
	}
	defer windows.CoUninitialize()
	manager, err := activationManager()
	if err != nil {
		t.Fatal(err)
	}
	manager.release()
}

func TestProgress(t *testing.T) {
	if os.Getenv("WEI_TEST_PROGRESS") != "1" {
		t.Skip("requires an interactive Windows desktop")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
		t.Fatal(err)
	}
	defer windows.CoUninitialize()
	stop, err := progress()
	if err != nil {
		t.Fatal(err)
	}
	stop()
}
