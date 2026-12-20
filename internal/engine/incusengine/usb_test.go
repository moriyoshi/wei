package incusengine

import (
	"context"
	"errors"
	"strings"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

func withUSB(c config.USB) rigOpt { return func(o *Options) { o.Config.USB = c } }

func usbDev(bus, addr uint64, vid, pid, serial string, classes ...uint64) iapi.ResourcesUSBDevice {
	d := iapi.ResourcesUSBDevice{BusAddress: bus, DeviceAddress: addr, VendorID: vid, ProductID: pid, Serial: serial, Vendor: "Vendor " + vid, Product: "Product " + pid, Speed: 480}
	if len(classes) == 0 {
		classes = []uint64{255}
	}
	for i, c := range classes {
		d.Interfaces = append(d.Interfaces, iapi.ResourcesUSBDeviceInterface{ClassID: c, Number: uint64(i)})
	}
	return d
}

var (
	usbBoard = usbDev(1, 3, "0483", "df11", "SERIAL-ONE", 254)
	usbHub   = usbDev(1, 1, "1d6b", "0002", "", 9)
	usbKbd   = func() iapi.ResourcesUSBDevice {
		d := usbDev(1, 4, "046d", "c31c", "", 3)
		d.Interfaces[0].SubClassID = 1
		return d
	}()
	usbTwinA = usbDev(2, 5, "10c4", "ea60", "")
	usbTwinB = usbDev(2, 6, "10c4", "ea60", "")
)

func (r *rig) usbSetup(machines ...string) context.Context {
	r.t.Helper()
	ctx := context.Background()
	var ms []api.MachineSpec
	for _, n := range machines {
		ms = append(ms, machineSpec(n))
	}
	r.put("lab", ms...)
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	r.inc.SetHostUSB([]iapi.ResourcesUSBDevice{usbHub, usbBoard, usbKbd, usbTwinA, usbTwinB})
	return ctx
}

func (r *rig) usbChanges() []api.ChangeEntry {
	r.t.Helper()
	l, err := r.cl.List(changelog.Query{Kinds: []string{api.ChangeUSB}, Limit: 200})
	if err != nil {
		r.t.Fatal(err)
	}
	return l.Entries
}

func engineErr(t *testing.T, err error, code string) *engine.Error {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) {
		t.Fatalf("want an engine error with code %q, got %v", code, err)
	}
	if ee.Code != code {
		t.Fatalf("code %q (%s), want %q", ee.Code, ee.Message, code)
	}
	return ee
}

func TestUSBHostListSaysWhatCanBeAttachedAndWhoHasIt(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	l, err := r.eng.USBHostDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range l.Devices {
		ids = append(ids, d.ID)
	}
	if strings.Join(ids, " ") != "1-1 1-3 1-4 2-5 2-6" {
		t.Fatalf("by bus and address: %v", ids)
	}
	by := map[string]api.USBHostDevice{}
	for _, d := range l.Devices {
		by[d.ID] = d
	}
	if !by["1-3"].Attachable || by["1-3"].Serial != "SERIAL-ONE" || by["1-3"].Vendor != "Vendor 0483" {
		t.Errorf("the board: %+v", by["1-3"])
	}
	if by["1-1"].Attachable || !strings.Contains(by["1-1"].Reason, "hub") {
		t.Errorf("a hub is never attached: %+v", by["1-1"])
	}
	if by["1-4"].Attachable || !strings.Contains(by["1-4"].Reason, "keyboard") {
		t.Errorf("a keyboard is never attached: %+v", by["1-4"])
	}
	if !l.Settings.Enabled || l.Settings.Spec != "refuse" || l.Settings.AllowIsolated {
		t.Errorf("the settings: %+v", l.Settings)
	}
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	l, _ = r.eng.USBHostDevices(ctx)
	for _, d := range l.Devices {
		held := len(d.HeldBy) == 1 && d.HeldBy[0] == api.USBHolder{Environment: "lab", Machine: "web"}
		if (d.ID == "1-3") != held {
			t.Errorf("%s held by %v", d.ID, d.HeldBy)
		}
	}
}

func TestUSBAttachAddsAMarkedIncusDeviceThatIsPinnedAndNotRequired(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	inst := r.machine("lab", "web").Instance

	a, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "0483:df11", VendorID: "0483", ProductID: "df11"}, "socket")
	if err != nil {
		t.Fatal(err)
	}
	if a.By != api.USBByPerson || a.Serial != "SERIAL-ONE" || a.Bus != 0 {
		t.Errorf("a device with a serial number is matched by it, not its place: %+v", a)
	}
	in, _ := r.inc.Instance(inst)
	dev := in.Devices[api.USBDevicePrefix+a.ID]
	want := map[string]string{"type": "usb", "vendorid": "0483", "productid": "df11", "serial": "SERIAL-ONE", "required": "false"}
	if len(dev) != len(want) {
		t.Fatalf("the Incus device: %v", dev)
	}
	for k, v := range want {
		if dev[k] != v {
			t.Errorf("%s = %q, want %q (%v)", k, dev[k], v, dev)
		}
	}
	var rec machine.USBRecord
	if !machine.Decode(in.Config, api.USBKeyPrefix+a.ID, &rec) || rec.UUID == "" || rec.UUID != in.Config["volatile.uuid"] || rec.By != "person" {
		t.Errorf("the record of ours: %+v", rec)
	}
	if got := r.inc.USBPassedTo(inst); len(got) != 1 || got[0].VendorID != "0483" {
		t.Errorf("Incus passes the device in at once on a running machine (hotplug): %v", got)
	}
	if m := r.machine("lab", "web"); len(m.USB) != 1 || m.USB[0].ID != a.ID {
		t.Errorf("Machine.usb: %+v", m.USB)
	}
	list, err := r.eng.USBAttachments(ctx, "lab", "web")
	if err != nil || len(list) != 1 || list[0].Present == nil || !*list[0].Present {
		t.Errorf("%+v %v", list, err)
	}

	// A twin with no serial number is pinned by its place, so that the other twin is never taken.
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "2-6"}, "web"); err != nil {
		t.Fatal(err)
	}
	in, _ = r.inc.Instance(inst)
	var twin map[string]string
	for n, d := range in.Devices {
		if strings.HasPrefix(n, api.USBDevicePrefix) && d["productid"] == "ea60" {
			twin = d
		}
	}
	if twin["busnum"] != "2" || twin["devnum"] != "6" || twin["serial"] != "" {
		t.Errorf("the twin: %v", twin)
	}
	passed := r.inc.USBPassedTo(inst)
	if len(passed) != 2 {
		t.Fatalf("the board and one twin: %v", passed)
	}
	for _, d := range passed {
		if d.ProductID == "ea60" && d.DeviceAddress != 6 {
			t.Errorf("the wrong twin was passed in: %v", d)
		}
	}
}

func TestUSBOneDeviceToOneMachineAndTheRefusalNamesIt(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web", "db")
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	_, err := r.eng.USBAttach(ctx, "lab", "db", api.USBAttachRequest{Device: "1-3"}, "web")
	ee := engineErr(t, err, api.CodeUSBInUse)
	if !strings.Contains(ee.Message, `"web"`) {
		t.Errorf("the refusal names the machine that has it: %s", ee.Message)
	}
	_, err = r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	engineErr(t, err, api.CodeUSBInUse)
	// Detached, it goes to the other.
	if _, err := r.eng.USBDetach(ctx, "lab", "web", "0483:df11", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.USBAttach(ctx, "lab", "db", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	var refused int
	for _, e := range r.usbChanges() {
		if e.Action == api.ChangeUSBRefused && e.Outcome == api.OutcomeRefused {
			refused++
		}
	}
	if refused != 2 {
		t.Errorf("both refusals are in the change log: %d", refused)
	}
}

// An Incus instance that is not a wei machine and passes the device in is not changed, and the device is not given to a machine.
func TestUSBADeviceOfAnInstanceThatIsNotOursIsRefusedAndLeftAlone(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	err := r.inc.CreateInstance(ctx, iapi.InstancesPost{Name: "somebody-elses", Type: iapi.InstanceTypeContainer, InstancePut: iapi.InstancePut{
		Devices: map[string]map[string]string{"stick": {"type": "usb", "vendorid": "0483", "productid": "df11"}}}},
		incus.ImageRef{Server: box.Remotes["images"].URL, Protocol: "simplestreams", Alias: "debian/13/cloud", Type: "container"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := r.eng.USBHostDevices(ctx)
	for _, d := range l.Devices {
		if d.ID == "1-3" && (len(d.HeldBy) != 1 || d.HeldBy[0].Instance != "somebody-elses" || d.HeldBy[0].Machine != "") {
			t.Errorf("held by %v", d.HeldBy)
		}
	}
	_, err = r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	ee := engineErr(t, err, api.CodeUSBInUse)
	if !strings.Contains(ee.Message, "somebody-elses") || !strings.Contains(ee.Message, "not a machine of wei's") {
		t.Errorf("%s", ee.Message)
	}
	in, _ := r.inc.Instance("somebody-elses")
	if len(in.Devices) != 1 || in.Devices["stick"]["productid"] != "df11" {
		t.Errorf("an instance that is not ours was changed: %v", in.Devices)
	}
}

func TestUSBRefusalsNameTheReasonAndTheWrongThings(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	for dev, why := range map[string]string{"1-1": "hub", "1-4": "keyboard"} {
		_, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: dev}, "web")
		if ee := engineErr(t, err, api.CodeUSBRefused); !strings.Contains(ee.Message, why) {
			t.Errorf("%s: %s", dev, ee.Message)
		}
	}
	_, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "9-9"}, "web")
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindNotFound || !strings.Contains(ee.Message, "up to 10 seconds old") {
		t.Errorf("a device the host does not have, and Incus's list may be stale: %v", err)
	}
	_, err = r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "10c4:ea60"}, "web")
	if ee := engineErr(t, err, api.CodeUSBAmbiguous); !strings.Contains(ee.Message, "2-5") || !strings.Contains(ee.Message, "2-6") {
		t.Errorf("%s", ee.Message)
	}
	_, err = r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3", VendorID: "dead", ProductID: "beef"}, "web")
	engineErr(t, err, api.CodeUSBChanged)
	_, err = r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "whatever"}, "web")
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindInvalid || len(ee.Fields) == 0 || ee.Fields[0].Pointer != "/device" {
		t.Errorf("a bad device names the field: %v", err)
	}
	if in, _ := r.inc.Instance(r.machine("lab", "web").Instance); len(usbEntriesFull(in)) != 0 {
		t.Errorf("a refusal changes nothing")
	}
}

func TestUSBTheDaemonsListsAreHonoured(t *testing.T) {
	r := newRig(t, withUSB(config.USB{Deny: []string{"0483:*"}}))
	ctx := r.usbSetup("web")
	_, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	if ee := engineErr(t, err, api.CodeUSBRefused); !strings.Contains(ee.Message, "usb.deny") {
		t.Errorf("%s", ee.Message)
	}
	r2 := newRig(t, withUSB(config.USB{Allow: []string{"10c4:ea60"}}))
	ctx = r2.usbSetup("web")
	_, err = r2.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	if ee := engineErr(t, err, api.CodeUSBRefused); !strings.Contains(ee.Message, "usb.allow") {
		t.Errorf("%s", ee.Message)
	}
	if _, err := r2.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "2-5"}, "web"); err != nil {
		t.Errorf("a listed device: %v", err)
	}
	off := false
	r3 := newRig(t, withUSB(config.USB{Enabled: &off}))
	ctx = r3.usbSetup("web")
	_, err = r3.eng.USBHostDevices(ctx)
	engineErr(t, err, api.CodeUSBOff)
	_, err = r3.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	engineErr(t, err, api.CodeUSBOff)
}

func TestUSBAnIsolatedMachineRefusesAndAStartIsRefusedForOneThatBecameIsolated(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("lab", isolated(api.IsolationAlone)("web"), machineSpec("db"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	r.inc.SetHostUSB([]iapi.ResourcesUSBDevice{usbBoard})
	_, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	ee := engineErr(t, err, api.CodeUSBIsolated)
	if !strings.Contains(ee.Message, "isolation") || !strings.Contains(ee.Message, "usb.allow_isolated") {
		t.Errorf("the refusal names the field and the setting: %s", ee.Message)
	}
	if got := r.inc.USBPassedTo(r.machine("lab", "web").Instance); len(got) != 0 {
		t.Errorf("nothing was passed in: %v", got)
	}
	// A machine that is not isolated takes it; then it is isolated and not started until the device goes.
	if _, err := r.eng.USBAttach(ctx, "lab", "db", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.Halt(ctx, "lab", api.StoppingRequest{Machines: []api.Name{"db"}}))
	r.put("lab", isolated(api.IsolationAlone)("web"), isolated(api.IsolationAlone)("db"))
	op := r.wait(r.eng.Up(ctx, "lab", api.ProvisioningRequest{Machines: []api.Name{"db"}, Provision: api.ProvisionAuto, Parallel: true}))
	if op.Status == api.OpSucceeded || !strings.Contains(op.Error, "USB") {
		t.Errorf("an isolated machine with a USB device is not started: %s %q", op.Status, op.Error)
	}
	if _, err := r.eng.USBDetach(ctx, "lab", "db", "0483:df11", "web"); err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.Up(ctx, "lab", api.ProvisioningRequest{Machines: []api.Name{"db"}, Provision: api.ProvisionAuto, Parallel: true}))
}

func TestUSBAllowIsolatedLetsAnIsolatedMachineHaveOneAndSaysSo(t *testing.T) {
	r := newRig(t, withUSB(config.USB{AllowIsolated: true}))
	ctx := context.Background()
	r.put("lab", isolated(api.IsolationAlone)("web"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	r.inc.SetHostUSB([]iapi.ResourcesUSBDevice{usbBoard})
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	var said bool
	for _, e := range r.usbChanges() {
		said = said || e.Action == api.ChangeUSBAttach && strings.Contains(e.Detail, "isolated")
	}
	if !said {
		t.Errorf("the change log says that the machine is isolated: %+v", r.usbChanges())
	}
}

func TestUSBOnlyWhatWeAddedIsTouched(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	inst := r.machine("lab", "web").Instance
	// Somebody's own usb device, and one that only has our prefix: neither is an attachment, and neither is changed by anything.
	full, etag, _ := r.inc.GetInstance(ctx, inst)
	in := *full
	put := in.Writable()
	put.Devices = map[string]map[string]string{}
	for k, v := range in.Devices {
		put.Devices[k] = v
	}
	put.Devices["mine"] = map[string]string{"type": "usb", "vendorid": "0000", "productid": "0000"}
	put.Devices[api.USBDevicePrefix+"imposter"] = map[string]string{"type": "usb", "vendorid": "1111", "productid": "2222"}
	if err := r.inc.UpdateInstance(ctx, inst, put, etag); err != nil {
		t.Fatal(err)
	}
	r.eng.refresh(ctx, inst)
	if len(r.machine("lab", "web").USB) != 0 {
		t.Fatalf("neither is an attachment: %+v", r.machine("lab", "web").USB)
	}
	a, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	// `up` rebuilds the devices of the spec and keeps what is not ours (and our attachment).
	r.ok(r.eng.Reload(ctx, "lab", upReq()))
	in, _ = r.inc.Instance(inst)
	for _, n := range []string{"mine", api.USBDevicePrefix + "imposter", api.USBDevicePrefix + a.ID} {
		if _, ok := in.Devices[n]; !ok {
			t.Errorf("device %s was dropped: %v", n, in.Devices)
		}
	}
	if _, err := r.eng.USBDetach(ctx, "lab", "web", a.ID, "web"); err != nil {
		t.Fatal(err)
	}
	in, _ = r.inc.Instance(inst)
	if _, ok := in.Devices["mine"]; !ok {
		t.Errorf("detach took a device that is not ours")
	}
	if _, ok := in.Devices[api.USBDevicePrefix+"imposter"]; !ok {
		t.Errorf("detach took a device that is not ours")
	}
	if _, ok := in.Config[api.USBKeyPrefix+a.ID]; ok {
		t.Errorf("the record stayed")
	}
	if _, err := r.eng.USBDetach(ctx, "lab", "web", "imposter", "web"); err == nil {
		t.Errorf("a device that is not an attachment is not detached")
	}
}

func TestUSBDetachFindsTheDeviceByIdIdsOrPlaceAndSaysWhenItCan(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	a, _ := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	b, _ := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "2-5"}, "web")
	c, _ := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "2-6"}, "web")
	if a.ID == "" || b.ID == c.ID {
		t.Fatalf("ids: %s %s %s", a.ID, b.ID, c.ID)
	}
	_, err := r.eng.USBDetach(ctx, "lab", "web", "10c4:ea60", "web")
	engineErr(t, err, api.CodeUSBAmbiguous)
	if got, err := r.eng.USBDetach(ctx, "lab", "web", "2-5", "socket"); err != nil || got.ID != b.ID {
		t.Errorf("by place: %+v %v", got, err)
	}
	if got, err := r.eng.USBDetach(ctx, "lab", "web", "10c4:ea60", "socket"); err != nil || got.ID != c.ID {
		t.Errorf("by ids, now only one: %+v %v", got, err)
	}
	if got, err := r.eng.USBDetach(ctx, "lab", "web", a.ID, "socket"); err != nil || got.ID != a.ID {
		t.Errorf("by id: %+v %v", got, err)
	}
	if _, err := r.eng.USBDetach(ctx, "lab", "web", a.ID, "socket"); err == nil {
		t.Error("nothing is left")
	} else if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindNotFound {
		t.Errorf("%v", err)
	}
}

func TestUSBDestroyDetachesAndTheChangeLogHasNoSerial(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.Destroy(ctx, "lab", api.StoppingRequest{}))
	l, _ := r.eng.USBHostDevices(ctx)
	for _, d := range l.Devices {
		if len(d.HeldBy) != 0 {
			t.Errorf("%s is held after the destroy: %v", d.ID, d.HeldBy)
		}
	}
	var attach, detach int
	for _, e := range r.usbChanges() {
		if strings.Contains(e.Subject+e.Detail, "SERIAL-ONE") {
			t.Errorf("a serial number is in the change log: %+v", e)
		}
		switch e.Action {
		case api.ChangeUSBAttach:
			attach++
			if e.Subject != "0483:df11" || e.By != "web" || e.Outcome != api.OutcomeOK || e.Environment != "lab" || len(e.Machines) != 1 {
				t.Errorf("%+v", e)
			}
		case api.ChangeUSBDetach:
			detach++
			if e.By != "daemon" || !strings.Contains(e.Detail, "destroyed") {
				t.Errorf("%+v", e)
			}
		}
	}
	if attach != 1 || detach != 1 {
		t.Errorf("attach %d, detach %d", attach, detach)
	}
	// A machine made again has nothing of the old one.
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	if m := r.machine("lab", "web"); len(m.USB) != 0 {
		t.Errorf("%+v", m.USB)
	}
}

// An instance copied from a machine of ours has the device and the record of the original, with its own uuid: that is no attachment,
// and `up` takes it off so that the host's device is not passed to a second instance.
func TestUSBACopyOfAnInstanceDoesNotKeepTheAttachment(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	a, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	inst := r.machine("lab", "web").Instance
	full, etag, _ := r.inc.GetInstance(ctx, inst)
	in := *full
	put := in.Writable()
	put.Config = map[string]string{}
	for k, v := range in.Config {
		put.Config[k] = v
	}
	var rec machine.USBRecord
	machine.Decode(put.Config, api.USBKeyPrefix+a.ID, &rec)
	rec.UUID = "11111111-2222-3333-4444-555555555555" // what a copy carries: the original's record, in an instance with another uuid
	put.Config[api.USBKeyPrefix+a.ID] = machine.Encode(rec)
	if err := r.inc.UpdateInstance(ctx, inst, put, etag); err != nil {
		t.Fatal(err)
	}
	r.eng.refresh(ctx, inst)
	if m := r.machine("lab", "web"); len(m.USB) != 0 {
		t.Errorf("not an attachment of this instance: %+v", m.USB)
	}
	r.ok(r.eng.Reload(ctx, "lab", upReq()))
	if got, _ := r.inc.Instance(inst); got.Devices[api.USBDevicePrefix+a.ID] != nil || got.Config[api.USBKeyPrefix+a.ID] != "" {
		t.Errorf("the copy's device was not taken off: %v", got.Devices)
	}
}

func TestUSBAVMTakesItStoppedToo(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("lab", machineSpec("web", func(m *api.MachineSpec) { m.Type = api.MachineVM }))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	r.ok(r.eng.Halt(ctx, "lab", api.StoppingRequest{}))
	r.inc.SetHostUSB([]iapi.ResourcesUSBDevice{usbBoard})
	inst := r.machine("lab", "web").Instance
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web"); err != nil {
		t.Fatal(err)
	}
	if got := r.inc.USBPassedTo(inst); len(got) != 0 {
		t.Errorf("a stopped machine has nothing passed in: %v", got)
	}
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	if got := r.inc.USBPassedTo(inst); len(got) != 1 {
		t.Errorf("started, it has the device: %v", got)
	}
	// Unplugged: still attached, not present, and the machine starts without it (required is false).
	r.inc.UnplugUSB(1, 3)
	list, _ := r.eng.USBAttachments(ctx, "lab", "web")
	if len(list) != 1 || list[0].Present == nil || *list[0].Present {
		t.Errorf("%+v", list)
	}
	r.ok(r.eng.Halt(ctx, "lab", api.StoppingRequest{}))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
}

// What a Vagrantfile wishes: under usb.spec: honor, `up` attaches the devices the host has (and the rules allow), says in the log of the
// operation what it can't, and takes away what the Vagrantfile no longer lists; a person's attachments stay.
func TestUSBTheVagrantfilesWishesUnderHonor(t *testing.T) {
	r := newRig(t, withUSB(config.USB{Spec: api.USBSpecHonor}))
	ctx := context.Background()
	r.inc.SetHostUSB([]iapi.ResourcesUSBDevice{usbBoard, usbHub, usbTwinA, usbTwinB})
	wish := func(vid, pid, serial string) api.USBSpec {
		return api.USBSpec{VendorID: vid, ProductID: pid, Serial: serial}
	}
	web := func(w ...api.USBSpec) api.MachineSpec {
		return machineSpec("web", func(m *api.MachineSpec) { m.USB = w })
	}
	r.put("lab", web(wish("0483", "df11", ""), wish("10c4", "ea60", ""), wish("1d6b", "0002", ""), wish("dead", "beef", "")))
	op := r.ok(r.eng.Up(ctx, "lab", upReq()))
	steps := r.steps(op.ID)
	m := r.machine("lab", "web")
	have := map[string]api.USBAttachment{}
	for _, u := range m.USB {
		have[u.VendorID+":"+u.ProductID] = u
	}
	if len(have) != 2 || have["0483:df11"].By != api.USBByVagrantfile || have["dead:beef"].By != api.USBByVagrantfile {
		t.Fatalf("the board, and the device that is not plugged in yet (hot-plugged when it is): %+v", m.USB)
	}
	for _, want := range []string{"2 devices of the host have these ids", "a USB hub"} {
		if !strings.Contains(steps, want) {
			t.Errorf("the log of the operation lacks %q:\n%s", want, steps)
		}
	}
	// A person's own attachment, then the Vagrantfile drops the board and the absent one.
	if _, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "2-5"}, "web"); err != nil {
		t.Fatal(err)
	}
	r.put("lab", web())
	r.ok(r.eng.Reload(ctx, "lab", upReq()))
	m = r.machine("lab", "web")
	if len(m.USB) != 1 || m.USB[0].By != api.USBByPerson {
		t.Errorf("only the person's stays: %+v", m.USB)
	}
	// A wish for a device another machine has is not attached.
	r.put("lab", web(wish("10c4", "ea60", "")), machineSpec("db"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	if m := r.machine("lab", "web"); len(m.USB) != 1 {
		t.Errorf("%+v", m.USB)
	}
}

// Under the default usb.spec (refuse) a wish that is in a stored spec anyway (an old one) is not carried out, and what a Vagrantfile
// attached before is taken off at the next `up`.
func TestUSBWishesAreNotCarriedOutUnlessTheDaemonHonorsThem(t *testing.T) {
	r := newRig(t, withUSB(config.USB{Spec: api.USBSpecHonor}))
	ctx := context.Background()
	r.inc.SetHostUSB([]iapi.ResourcesUSBDevice{usbBoard})
	spec := machineSpec("web", func(m *api.MachineSpec) { m.USB = []api.USBSpec{{VendorID: "0483", ProductID: "df11"}} })
	r.put("lab", spec)
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	if len(r.machine("lab", "web").USB) != 1 {
		t.Fatal("honored")
	}
	r.restart(withUSB(config.USB{}))
	r.ok(r.eng.Reload(ctx, "lab", upReq()))
	if m := r.machine("lab", "web"); len(m.USB) != 0 {
		t.Errorf("the daemon no longer honors it: %+v", m.USB)
	}
	r.restart(withUSB(config.USB{}))
}

func usbEntriesFull(in iapi.InstanceFull) []machine.USBEntry {
	l, _ := machine.USBEntries(&in.Instance)
	return l
}

// Incus 7.7's resources API reports every serial number as empty, while its `usb` device matches on the real one: the engine reads the
// serial numbers from sysfs. (The fake Incus reproduces the empty serial: this test fails for code that uses the list's serial.)
func TestUSBSerialNumbersComeFromSysfsNotFromIncusResources(t *testing.T) {
	r := newRig(t)
	ctx := r.usbSetup("web")
	devs, _ := r.inc.ListUSBDevices(ctx)
	for _, d := range devs {
		if d.Serial != "" {
			t.Fatalf("the fake's resources list must have empty serial numbers, as Incus 7.7's has: %+v", d)
		}
	}
	l, _ := r.eng.USBHostDevices(ctx)
	for _, d := range l.Devices {
		if d.ID == "1-3" && d.Serial != "SERIAL-ONE" {
			t.Errorf("the host list has the serial from sysfs: %+v", d)
		}
	}
	a, err := r.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	if err != nil || a.Serial != "SERIAL-ONE" {
		t.Fatalf("%+v %v", a, err)
	}
	if got := r.inc.USBPassedTo(r.machine("lab", "web").Instance); len(got) != 1 {
		t.Errorf("a `usb` device with the serial from sysfs matches the device, as Incus's own matching does: %v", got)
	}

	// With no serial to be read (sysfs says nothing), the device is pinned by its ids alone, never by bus and device number: the kernel gives
	// a device a new number at every re-plug, and Incus hot-plugs it again by itself.
	r2 := newRig(t, func(o *Options) { o.USBSerial = func(uint64, uint64) string { return "" } })
	ctx = r2.usbSetup("web")
	a, err = r2.eng.USBAttach(ctx, "lab", "web", api.USBAttachRequest{Device: "1-3"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	inst := r2.machine("lab", "web").Instance
	in, _ := r2.inc.Instance(inst)
	dev := in.Devices[api.USBDevicePrefix+a.ID]
	if dev["vendorid"] != "0483" || dev["serial"] != "" || dev["busnum"] != "" || dev["devnum"] != "" || a.Serial != "" || a.Bus != 0 {
		t.Errorf("pinned by ids alone: %v %+v", dev, a)
	}
	r2.inc.UnplugUSB(1, 3)
	moved := usbBoard
	moved.DeviceAddress = 9 // plugged in again: a new device number
	r2.inc.PlugUSB(moved)
	if got := r2.inc.USBPassedTo(inst); len(got) != 1 || got[0].DeviceAddress != 9 {
		t.Errorf("after a re-plug the device is in the machine again: %v", got)
	}
	list, _ := r2.eng.USBAttachments(ctx, "lab", "web")
	if len(list) != 1 || list[0].Present == nil || !*list[0].Present {
		t.Errorf("%+v", list)
	}
}
