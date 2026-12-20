package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/windows"
)

// SDK declarations: windows.management.deployment.h, windows.foundation.h,
// asyncinfo.h and ShObjIdl_core.h. Vtable slots include the base interface.
type object struct{ table *[34]uintptr }
type hr int32

func (h hr) check(op string) error {
	if h < 0 {
		return fmt.Errorf("%s failed (HRESULT 0x%08X)", op, uint32(h))
	}
	return nil
}

func method[T any](o *object, index int) T {
	var fn T
	purego.RegisterFunc(&fn, o.table[index])
	return fn
}
func (o *object) release() { method[func(*object) uint32](o, 2)(o) }
func guid(value string) *windows.GUID {
	g, err := windows.GUIDFromString("{" + value + "}")
	if err != nil {
		panic(err)
	}
	return &g
}
func (o *object) query(iid string) (*object, error) {
	var result *object
	code := method[func(*object, *windows.GUID, **object) hr](o, 0)(o, guid(iid), &result)
	return result, code.check("QueryInterface")
}

var combase = windows.NewLazySystemDLL("combase.dll")

func bind[T any](name string) T {
	var fn T
	purego.RegisterFunc(&fn, combase.NewProc(name).Addr())
	return fn
}

type hstring uintptr

func str(s string) (hstring, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h hstring
	code := bind[func(*uint16, uint32, *hstring) hr]("WindowsCreateString")(&u[0], uint32(len(u)-1), &h)
	return h, code.check("WindowsCreateString")
}
func (s hstring) free() { bind[func(hstring) hr]("WindowsDeleteString")(s) }
func instance(class, iid string) (*object, error) {
	name, err := str("Windows.Management.Deployment." + class)
	if err != nil {
		return nil, err
	}
	defer name.free()
	var obj *object
	if err := bind[func(hstring, **object) hr]("RoActivateInstance")(name, &obj).check(class); err != nil {
		return nil, err
	}
	defer obj.release()
	return obj.query(iid)
}

func fileURI(path string) (*object, error) {
	name, err := str("Windows.Foundation.Uri")
	if err != nil {
		return nil, err
	}
	defer name.free()
	var factory *object
	if err := bind[func(hstring, *windows.GUID, **object) hr]("RoGetActivationFactory")(name, guid("44a9796f-723e-4fdf-a218-033e75b0c084"), &factory).check("Uri factory"); err != nil {
		return nil, err
	}
	defer factory.release()
	address, err := str((&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path)}).String())
	if err != nil {
		return nil, err
	}
	defer address.free()
	var uri *object
	code := method[func(*object, hstring, **object) hr](factory, 6)(factory, address, &uri)
	return uri, code.check("CreateUri")
}

func deploymentObjects(path string, deploy func(manager, uri, options *object) error) error {
	if err := bind[func(uint32) hr]("RoInitialize")(1).check("Initialize Windows Runtime"); err != nil {
		return err
	}
	defer bind[func()]("RoUninitialize")()
	manager, err := instance("PackageManager", "1aa79035-cc71-4b2e-80a6-c7041d8579a7")
	if err != nil {
		return err
	}
	defer manager.release()
	options, err := instance("AddPackageOptions", "05cee018-f68f-422b-95a4-66679ec77fc0")
	if err != nil {
		return err
	}
	defer options.release()
	// IAddPackageOptions.put_AllowUnsigned. Leave forced shutdown and downgrade off.
	if err := method[func(*object, uint8) hr](options, 33)(options, 1).check("AllowUnsigned"); err != nil {
		return err
	}
	uri, err := fileURI(path)
	if err != nil {
		return err
	}
	defer uri.release()
	return deploy(manager, uri, options)
}

func addPackage(path string) error {
	return deploymentObjects(path, func(manager, uri, options *object) error {
		var task *object
		code := method[func(*object, *object, *object, **object) hr](manager, 7)(manager, uri, options, &task)
		if err := code.check("AddPackageByUriAsync"); err != nil {
			return err
		}
		defer task.release()
		info, err := task.query("00000036-0000-0000-c000-000000000046")
		if err != nil {
			return err
		}
		defer info.release()
		status := method[func(*object, *int32) hr](info, 7)
		for {
			var state int32
			if err := status(info, &state).check("Deployment status"); err != nil {
				return err
			}
			if state == 1 {
				return nil
			}
			if state != 0 {
				var failure hr
				if err := method[func(*object, *hr) hr](info, 8)(info, &failure).check("Deployment error"); err != nil {
					return err
				}
				return fmt.Errorf("installation failed (0x%08X). Quit wei and check that Windows App Runtime 1.8 x64 is installed", uint32(failure))
			}
			time.Sleep(150 * time.Millisecond)
		}
	})
}

func activationManager() (*object, error) {
	return createCOM("45ba127d-10a8-46ea-8ab7-56ea9078943c", "2e941141-7f97-4756-ba1d-9decde894a3d", 4)
}

func createCOM(class, iid string, context uint32) (*object, error) {
	var manager *object
	create := windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	var newCOM func(*windows.GUID, uintptr, uint32, *windows.GUID, **object) hr
	purego.RegisterFunc(&newCOM, create.Addr())
	code := newCOM(guid(class), 0, context, guid(iid), &manager)
	return manager, code.check("Create Windows component")
}

func activate() error {
	manager, err := activationManager()
	if err != nil {
		return err
	}
	defer manager.release()
	// Activation can still succeed if Windows declines foreground focus.
	_, _, _ = windows.NewLazySystemDLL("ole32.dll").NewProc("CoAllowSetForegroundWindow").Call(uintptr(unsafe.Pointer(manager)), 0)
	var pid uint32
	code := method[func(*object, *uint16, *uint16, uint32, *uint32) hr](manager, 3)(manager, windows.StringToUTF16Ptr(appID), nil, 0, &pid)
	return code.check("Installation succeeded but opening wei failed. Launch wei (Development) from Start. Activation")
}

// IProgressDialog owns its own message loop. Deployment cannot be canceled
// safely by closing the elevated process.
func progress() (func(), error) {
	dialog, err := createCOM("f8383852-fcd3-11d1-a6b9-006097df5bd4", "ebbc7c04-315e-11d2-b62f-006097df5bd4", 1)
	if err != nil {
		return nil, err
	}
	method[func(*object, *uint16) hr](dialog, 5)(dialog, windows.StringToUTF16Ptr("wei setup"))
	method[func(*object, uint32, *uint16, int32, uintptr) hr](dialog, 10)(dialog, 1, windows.StringToUTF16Ptr("Installing wei (Development)…"), 0, 0)
	const flags = 0x04 | 0x20 | 0x40 // NOTIME, MARQUEEPROGRESS, NOCANCEL
	code := method[func(*object, uintptr, uintptr, uint32, uintptr) hr](dialog, 3)(dialog, 0, 0, flags, 0)
	if err := code.check("Show progress"); err != nil {
		dialog.release()
		return nil, err
	}
	return func() { method[func(*object) hr](dialog, 4)(dialog); dialog.release() }, nil
}
