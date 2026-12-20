package enginetest

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/engine"
	machinepkg "github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/usbhost"
)

// The host's USB devices in machines, in the in-memory engine (docs/usb.md): the same rules as the Incus engine (they are the same
// functions of package usbhost), with an attachment kept as a record of the fake machine, which a destroy forgets as an instance's
// devices go with it. The host's devices are set by SetHostUSB, or read from the file named by USBHostEnv at every call (a scenario of the
// fake target writes it: it is how a scenario plugs a device in).

// USBHostEnv names a JSON file with the host's USB devices, a list of what `GET /1.0/resources` gives (bus_address, device_address,
// vendor_id, product_id, vendor, product, serial, interfaces: class_id, subclass_id...).
const USBHostEnv = "WEI_FAKE_USB_FILE"

var _ engine.USB = (*Fake)(nil)

type usbState struct {
	cfg     config.USB
	changes *changelog.Log
	host    []iapi.ResourcesUSBDevice
	hostSet bool
}

// SetUSB gives the fake the daemon's USB settings and the change log it writes to.
func (f *Fake) SetUSB(cfg config.USB, changes *changelog.Log) {
	f.mu.Lock()
	f.usb.cfg, f.usb.changes = cfg, changes
	f.mu.Unlock()
}

// SetHostUSB sets the devices the host has (instead of the file of USBHostEnv).
func (f *Fake) SetHostUSB(devs []iapi.ResourcesUSBDevice) {
	f.mu.Lock()
	f.usb.host, f.usb.hostSet = append([]iapi.ResourcesUSBDevice(nil), devs...), true
	f.mu.Unlock()
}

func (f *Fake) usbDevicesLocked() []iapi.ResourcesUSBDevice {
	if f.usb.hostSet {
		return f.usb.host
	}
	p := os.Getenv(USBHostEnv)
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []iapi.ResourcesUSBDevice
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}

func (f *Fake) usbOnLocked() error {
	if !f.usb.cfg.On() {
		return engine.ConflictCode(api.CodeUSBOff, "USB devices are turned off in this daemon's configuration (usb.enabled)")
	}
	return nil
}

// usbMatches is what a host device is to an attachment.
func usbMatches(a api.USBAttachment, d iapi.ResourcesUSBDevice) bool {
	return a.VendorID == d.VendorID && a.ProductID == d.ProductID && (a.Serial == "" || a.Serial == d.Serial) &&
		(a.Bus == 0 && a.Address == 0 || a.Bus == int(d.BusAddress) && a.Address == int(d.DeviceAddress))
}

// USBHostDevices implements engine.USB.
func (f *Fake) USBHostDevices(ctx context.Context) (api.USBHostList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.usbOnLocked(); err != nil {
		return api.USBHostList{}, err
	}
	out := api.USBHostList{Devices: []api.USBHostDevice{}, Settings: usbhost.Settings(f.usb.cfg)}
	for _, d := range f.usbDevicesLocked() {
		v := usbhost.View(d, f.usb.cfg)
		v.HeldBy = f.usbHoldersLocked(d)
		out.Devices = append(out.Devices, v)
	}
	sort.Slice(out.Devices, func(i, j int) bool {
		a, b := out.Devices[i], out.Devices[j]
		return a.Bus < b.Bus || a.Bus == b.Bus && a.Address < b.Address
	})
	return out, nil
}

func (f *Fake) usbHoldersLocked(d iapi.ResourcesUSBDevice) []api.USBHolder {
	out := []api.USBHolder{}
	for en, e := range f.envs {
		for mn, fm := range e.machines {
			for _, a := range fm.usb {
				if usbMatches(a, d) {
					out = append(out, api.USBHolder{Environment: en, Machine: mn})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Environment+"/"+out[i].Machine < out[j].Environment+"/"+out[j].Machine
	})
	return out
}

// USBAttachments implements engine.USB.
func (f *Fake) USBAttachments(ctx context.Context, env, machine string) ([]api.USBAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.usbOnLocked(); err != nil {
		return nil, err
	}
	_, fm, err := f.machine(env, machine)
	if err != nil {
		return nil, err
	}
	host := f.usbDevicesLocked()
	out := make([]api.USBAttachment, 0, len(fm.usb))
	for _, a := range fm.usb {
		p := false
		for _, d := range host {
			if usbMatches(a, d) {
				p = true
			}
		}
		a.Present = &p
		out = append(out, a)
	}
	return out, nil
}

func (f *Fake) usbLog(env, machine, action, subject, by, outcome, detail string) {
	f.usb.changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeUSB, Action: action, Subject: subject, Machines: []string{machine}, By: by, Outcome: outcome, Detail: detail})
}

// USBAttach implements engine.USB.
func (f *Fake) USBAttach(ctx context.Context, env, machine string, req api.USBAttachRequest, by string) (api.USBAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.usbOnLocked(); err != nil {
		return api.USBAttachment{}, err
	}
	if errs := req.Validate(); len(errs) > 0 {
		return api.USBAttachment{}, engine.Invalid(errs, "%s", errs.Error())
	}
	e, fm, err := f.machine(env, machine)
	if err != nil {
		return api.USBAttachment{}, err
	}
	if fm.state == api.StateNotCreated {
		return api.USBAttachment{}, engine.ConflictCode(api.CodeMachineNotCreated, "machine %q has no instance yet: run `up` first", machine)
	}
	target, _ := api.ParseUSBTarget(req.Device)
	host := f.usbDevicesLocked()
	var matches []iapi.ResourcesUSBDevice
	for _, d := range host {
		if target.ByAddress && int(d.BusAddress) == target.Bus && int(d.DeviceAddress) == target.Address ||
			!target.ByAddress && d.VendorID == target.VendorID && d.ProductID == target.ProductID {
			matches = append(matches, d)
		}
	}
	switch {
	case len(matches) == 0:
		return api.USBAttachment{}, engine.NotFound("the host has no USB device %s", req.Device)
	case len(matches) > 1:
		ids := make([]string, len(matches))
		for i, d := range matches {
			ids[i] = usbhost.ID(d)
		}
		return api.USBAttachment{}, engine.ConflictCode(api.CodeUSBAmbiguous, "%d devices of the host have the ids %s (%s): name one by its bus and address", len(matches), req.Device, strings.Join(ids, ", "))
	}
	d := matches[0]
	subject := d.VendorID + ":" + d.ProductID
	refuse := func(err *engine.Error) (api.USBAttachment, error) {
		f.usbLog(env, machine, api.ChangeUSBRefused, subject, by, api.OutcomeRefused, err.Message)
		return api.USBAttachment{}, err
	}
	if (req.VendorID != "" && req.VendorID != d.VendorID) || (req.ProductID != "" && req.ProductID != d.ProductID) {
		return api.USBAttachment{}, engine.ConflictCode(api.CodeUSBChanged, "the device at %s is %s now, not %s:%s: it was plugged in again; look at the list again", usbhost.ID(d), subject, req.VendorID, req.ProductID)
	}
	if why := usbhost.Refusal(d, f.usb.cfg); why != "" {
		return refuse(engine.ConflictCode(api.CodeUSBRefused, "the device %s (%s) can't be attached: it is %s", usbhost.ID(d), subject, why))
	}
	spec, inSpec := machineSpec(e, machine)
	if inSpec && spec.EffectiveIsolation().Rank() > 0 && !f.usb.cfg.AllowIsolated {
		return refuse(engine.ConflictCode(api.CodeUSBIsolated, "machine %q is isolated (isolation: %s): a USB network adapter would give it a way out that egress does not see, so USB devices are not attached to it. Turn isolation off for this machine, or set usb.allow_isolated in the daemon's configuration", machine, spec.EffectiveIsolation()))
	}
	if holders := f.usbHoldersLocked(d); len(holders) > 0 {
		h := holders[0]
		if h.Environment == env && h.Machine == machine {
			return refuse(engine.ConflictCode(api.CodeUSBInUse, "the device %s is already attached to machine %q", usbhost.ID(d), machine))
		}
		return refuse(engine.ConflictCode(api.CodeUSBInUse, "the device %s is attached to machine %q of environment %q: detach it there first (`wei usb detach`)", usbhost.ID(d), h.Machine, h.Environment))
	}
	if len(fm.usb) >= api.MaxUSBPerMachine {
		return api.USBAttachment{}, engine.Conflict("machine %q has %d USB devices, the most it may have", machine, len(fm.usb))
	}
	a := api.USBAttachment{VendorID: d.VendorID, ProductID: d.ProductID, Vendor: usbhost.Text(d.Vendor), Product: usbhost.Text(d.Product), Serial: d.Serial,
		By: api.USBByPerson, At: time.Now().UTC().Truncate(time.Second)}
	twins := 0
	for _, o := range host {
		if o.VendorID == d.VendorID && o.ProductID == d.ProductID && o.Serial == d.Serial && usbhost.ID(o) != usbhost.ID(d) {
			twins++
		}
	}
	if twins > 0 {
		a.Bus, a.Address = int(d.BusAddress), int(d.DeviceAddress)
	}
	a.ID = machinepkg.USBAttachmentID(a.VendorID, a.ProductID, a.Serial, a.Bus, a.Address)
	fm.usb = append(fm.usb, a)
	f.usbLog(env, machine, api.ChangeUSBAttach, subject, by, api.OutcomeOK, a.Product)
	go f.publishEnv(env)
	return a, nil
}

// USBDetach implements engine.USB.
func (f *Fake) USBDetach(ctx context.Context, env, machine, device, by string) (api.USBAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.usbOnLocked(); err != nil {
		return api.USBAttachment{}, err
	}
	_, fm, err := f.machine(env, machine)
	if err != nil {
		return api.USBAttachment{}, err
	}
	var found []int
	t, parsed := api.ParseUSBTarget(device)
	for i, a := range fm.usb {
		if a.ID == device || parsed && (t.ByAddress && a.Bus == t.Bus && a.Address == t.Address || !t.ByAddress && a.VendorID == t.VendorID && a.ProductID == t.ProductID) {
			found = append(found, i)
		}
	}
	for _, i := range found { // an exact id wins over a looser match
		if fm.usb[i].ID == device {
			found = []int{i}
			break
		}
	}
	switch len(found) {
	case 0:
		return api.USBAttachment{}, engine.NotFound("machine %q has no USB device %s", machine, device)
	case 1:
	default:
		return api.USBAttachment{}, engine.ConflictCode(api.CodeUSBAmbiguous, "machine %q has %d devices that match %s: name one by its id", machine, len(found), device)
	}
	a := fm.usb[found[0]]
	fm.usb = append(fm.usb[:found[0]:found[0]], fm.usb[found[0]+1:]...)
	f.usbLog(env, machine, api.ChangeUSBDetach, a.VendorID+":"+a.ProductID, by, api.OutcomeOK, a.Product)
	go f.publishEnv(env)
	return a, nil
}
