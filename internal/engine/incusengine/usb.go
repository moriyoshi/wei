package incusengine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/usbhost"
)

// The host's USB devices in machines (docs/usb.md; .agents/docs/design/usb-redirect.md, "Option C as planned"). Incus does the work: an
// attachment is a `usb` device of the instance and a record of ours, and Incus passes the device in (hotplug, a container's libusb node,
// a VM's whole device). What is here decides whether a person may, and keeps the books.

var _ engine.USB = (*Engine)(nil)

// usbMu serialises what decides "one device, one machine": two attaches of one device must not both see it free.
var usbMu sync.Mutex

func (e *Engine) usbOn() error {
	if !e.o.Config.USB.On() {
		return engine.ConflictCode(api.CodeUSBOff, "USB devices are turned off in this daemon's configuration (usb.enabled)")
	}
	return nil
}

// usbHolders says which instances have a `usb` device that matches d now: a machine of ours by its names, any other instance by its Incus name.
func usbHolders(d iapi.ResourcesUSBDevice, insts []iapi.Instance) []api.USBHolder {
	out := []api.USBHolder{}
	for i := range insts {
		in := &insts[i]
		devs := in.ExpandedDevices
		if len(devs) == 0 {
			devs = in.Devices
		}
		held := false
		for _, dev := range devs {
			if dev["type"] == "usb" && machine.USBMatches(dev, d) {
				held = true
				break
			}
		}
		if !held {
			continue
		}
		if env, name, ok := machine.Identity(in.Config, in.Name); ok {
			out = append(out, api.USBHolder{Environment: env, Machine: name})
		} else {
			out = append(out, api.USBHolder{Instance: in.Name})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Environment+"/"+out[i].Machine+"/"+out[i].Instance < out[j].Environment+"/"+out[j].Machine+"/"+out[j].Instance
	})
	return out
}

// usbList is the host's USB devices with their serial numbers: Incus's resources API leaves them empty (a bug of 7.7 that real devices
// show too), so they come from the host's sysfs.
func (e *Engine) usbList(ctx context.Context) ([]iapi.ResourcesUSBDevice, error) {
	devs, err := e.o.Incus.ListUSBDevices(ctx)
	if err != nil {
		return nil, err
	}
	serial := e.o.USBSerial
	if serial == nil {
		serial = usbhost.SysfsSerial
	}
	for i := range devs {
		if devs[i].Serial == "" {
			devs[i].Serial = serial(devs[i].BusAddress, devs[i].DeviceAddress)
		}
	}
	return devs, nil
}

func (e *Engine) usbHostView(d iapi.ResourcesUSBDevice, insts []iapi.Instance) api.USBHostDevice {
	v := usbhost.View(d, e.o.Config.USB)
	v.HeldBy = usbHolders(d, insts)
	return v
}

// USBHostDevices implements engine.USB.
func (e *Engine) USBHostDevices(ctx context.Context) (api.USBHostList, error) {
	if err := e.requireReady(); err != nil {
		return api.USBHostList{}, err
	}
	if err := e.usbOn(); err != nil {
		return api.USBHostList{}, err
	}
	devs, err := e.usbList(ctx)
	if err != nil {
		return api.USBHostList{}, wrap(err)
	}
	insts, err := e.o.Incus.ListInstancesLight(ctx)
	if err != nil {
		return api.USBHostList{}, wrap(err)
	}
	out := api.USBHostList{Devices: []api.USBHostDevice{}, Settings: usbhost.Settings(e.o.Config.USB)}
	for _, d := range devs {
		out.Devices = append(out.Devices, e.usbHostView(d, insts))
	}
	sort.Slice(out.Devices, func(i, j int) bool {
		a, b := out.Devices[i], out.Devices[j]
		if a.Bus != b.Bus {
			return a.Bus < b.Bus
		}
		return a.Address < b.Address
	})
	return out, nil
}

// USBAttachments implements engine.USB.
func (e *Engine) USBAttachments(ctx context.Context, env, name string) ([]api.USBAttachment, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	if err := e.usbOn(); err != nil {
		return nil, err
	}
	inst := e.instanceFor(env, name)
	if inst == nil {
		return []api.USBAttachment{}, nil
	}
	entries, _ := machine.USBEntries(&inst.Instance)
	host, herr := e.usbList(ctx)
	out := make([]api.USBAttachment, 0, len(entries))
	for _, u := range entries {
		a := u.Attachment()
		if herr == nil {
			p := slices.ContainsFunc(host, func(d iapi.ResourcesUSBDevice) bool { return machine.USBMatches(u.Device, d) })
			a.Present = &p
		}
		out = append(out, a)
	}
	return out, nil
}

// usbView is Machine.usb: what the instance's own records say, without a look at the host.
func usbView(inst *iapi.InstanceFull) []api.USBAttachment {
	entries, _ := machine.USBEntries(&inst.Instance)
	if len(entries) == 0 {
		return nil
	}
	out := make([]api.USBAttachment, 0, len(entries))
	for _, u := range entries {
		out = append(out, u.Attachment())
	}
	return out
}

// usbRefuse writes a refusal to the change log and returns the error.
func (e *Engine) usbRefuse(env, name, subject, by string, err *engine.Error) *engine.Error {
	e.o.Changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeUSB, Action: api.ChangeUSBRefused, Subject: subject, Machines: []string{name},
		By: by, Outcome: api.OutcomeRefused, Detail: err.Message})
	return err
}

// usbIsolation is the isolation the instance was made with (the machine's own record), as a rank.
func usbIsolation(inst *iapi.Instance) api.Isolation {
	var rec machine.EgressRecord
	machine.Decode(inst.Config, machine.KeyEgress, &rec)
	return api.Isolation(rec.Isolation)
}

func (e *Engine) usbIsolatedError(name string, iso api.Isolation) *engine.Error {
	return engine.ConflictCode(api.CodeUSBIsolated, "machine %q is isolated (isolation: %s): a USB network adapter would give it a way out that egress does not see, so USB devices are not attached to it. Turn isolation off for this machine, or set usb.allow_isolated in the daemon's configuration", name, iso)
}

// USBAttach implements engine.USB.
func (e *Engine) USBAttach(ctx context.Context, env, name string, req api.USBAttachRequest, by string) (api.USBAttachment, error) {
	if err := e.requireReady(); err != nil {
		return api.USBAttachment{}, err
	}
	if err := e.usbOn(); err != nil {
		return api.USBAttachment{}, err
	}
	if errs := req.Validate(); len(errs) > 0 {
		return api.USBAttachment{}, engine.Invalid(errs, "%s", errs.Error())
	}
	target, _ := api.ParseUSBTarget(req.Device)
	usbMu.Lock()
	defer usbMu.Unlock()
	instName := machine.InstanceName(env, name)
	inst := e.instanceFor(env, name)
	if inst == nil {
		return api.USBAttachment{}, engine.ConflictCode(api.CodeMachineNotCreated, "machine %q has no instance yet: run `up` first", name)
	}
	host, err := e.usbList(ctx)
	if err != nil {
		return api.USBAttachment{}, wrap(err)
	}
	var matches []iapi.ResourcesUSBDevice
	for _, d := range host {
		if target.ByAddress && int(d.BusAddress) == target.Bus && int(d.DeviceAddress) == target.Address ||
			!target.ByAddress && d.VendorID == target.VendorID && d.ProductID == target.ProductID {
			matches = append(matches, d)
		}
	}
	switch {
	case len(matches) == 0:
		// Incus keeps the host's device list for 10 seconds (shared/resources; seen on a real Incus), so a device plugged in just now is not in it yet.
		return api.USBAttachment{}, engine.NotFound("the host has no USB device %s (Incus's list of the host's USB devices can be up to 10 seconds old: if you have just plugged it in, wait and try again)", req.Device)
	case len(matches) > 1:
		ids := make([]string, len(matches))
		for i, d := range matches {
			ids[i] = usbhost.ID(d)
		}
		return api.USBAttachment{}, engine.ConflictCode(api.CodeUSBAmbiguous, "%d devices of the host have the ids %s (%s): name one by its bus and address", len(matches), req.Device, strings.Join(ids, ", "))
	}
	d := matches[0]
	subject := d.VendorID + ":" + d.ProductID
	if (req.VendorID != "" && req.VendorID != d.VendorID) || (req.ProductID != "" && req.ProductID != d.ProductID) {
		return api.USBAttachment{}, engine.ConflictCode(api.CodeUSBChanged, "the device at %s is %s now, not %s:%s: it was plugged in again; look at the list again", usbhost.ID(d), subject, req.VendorID, req.ProductID)
	}
	if why := usbhost.Refusal(d, e.o.Config.USB); why != "" {
		return api.USBAttachment{}, e.usbRefuse(env, name, subject, by, engine.ConflictCode(api.CodeUSBRefused, "the device %s (%s) can't be attached: it is %s", usbhost.ID(d), subject, why))
	}
	if iso := usbIsolation(&inst.Instance); iso.Rank() > 0 && !e.o.Config.USB.AllowIsolated {
		return api.USBAttachment{}, e.usbRefuse(env, name, subject, by, e.usbIsolatedError(name, iso))
	}
	rec, err := e.usbRecordFor(d, host, by)
	if err != nil {
		return api.USBAttachment{}, err
	}
	id := machine.USBAttachmentID(rec.VendorID, rec.ProductID, rec.Serial, rec.Bus, rec.Address)
	all, err := e.o.Incus.ListInstancesLight(ctx)
	if err != nil {
		return api.USBAttachment{}, wrap(err)
	}
	if err := e.usbCheckFree(d, all, env, name, id); err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) {
			return api.USBAttachment{}, e.usbRefuse(env, name, subject, by, ee)
		}
		return api.USBAttachment{}, err
	}
	var out api.USBAttachment
	err = e.usbUpdate(ctx, instName, func(put *iapi.InstancePut, cur *iapi.InstanceFull) error {
		if n := len(usbEntryIDs(&cur.Instance)); n >= api.MaxUSBPerMachine {
			return engine.Conflict("machine %q has %d USB devices, the most it may have", name, n)
		}
		rec.UUID = machine.InstanceUUID(cur.Config)
		if put.Devices == nil {
			put.Devices = map[string]map[string]string{}
		}
		put.Devices[machine.USBDeviceName(id)] = machine.USBDeviceConfig(rec)
		put.Config[machine.USBKey(id)] = machine.Encode(rec)
		out = machine.USBEntry{ID: id, Record: rec}.Attachment()
		return nil
	})
	if err != nil {
		return api.USBAttachment{}, err
	}
	detail := rec.Product
	if iso := usbIsolation(&inst.Instance); iso.Rank() > 0 {
		detail += " (the machine is isolated: " + string(iso) + ")"
	}
	e.o.Changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeUSB, Action: api.ChangeUSBAttach, Subject: subject, Machines: []string{name},
		By: by, Outcome: api.OutcomeOK, Detail: strings.TrimSpace(detail)})
	return out, nil
}

// usbRecordFor is the record of a new attachment of d. The ids always pin it; the serial number too when the device has one (read from sysfs).
// Only a device with a twin (the same ids and serial) is also pinned by its place, which the kernel changes at every re-plug, so the attachment
// of a twin ends when it is plugged in again; a device without a twin is not pinned by place, so Incus hot-plugs it again by itself.
func (e *Engine) usbRecordFor(d iapi.ResourcesUSBDevice, host []iapi.ResourcesUSBDevice, by string) (machine.USBRecord, error) {
	rec := machine.USBRecord{By: by, At: time.Now().UTC().Truncate(time.Second), VendorID: d.VendorID, ProductID: d.ProductID,
		Vendor: usbhost.Text(d.Vendor), Product: usbhost.Text(d.Product), Serial: d.Serial}
	if by != api.USBByVagrantfile {
		rec.By = api.USBByPerson
	}
	twins := 0
	for _, o := range host {
		if o.VendorID == d.VendorID && o.ProductID == d.ProductID && o.Serial == d.Serial &&
			!(o.BusAddress == d.BusAddress && o.DeviceAddress == d.DeviceAddress) {
			twins++
		}
	}
	if twins > 0 {
		rec.Bus, rec.Address = int(d.BusAddress), int(d.DeviceAddress)
	}
	if strings.ContainsAny(rec.Serial, "\x00\r\n") || len(rec.Serial) > 128 {
		return rec, engine.Conflict("the device's serial number is not usable (it has control characters or is very long)")
	}
	return rec, nil
}

// usbCheckFree refuses a device that another machine, or an instance of someone else's, has already (what Incus would take to match
// it), naming the holder.
func (e *Engine) usbCheckFree(d iapi.ResourcesUSBDevice, all []iapi.Instance, env, name, id string) error {
	for _, h := range usbHolders(d, all) {
		switch {
		case h.Environment == env && h.Machine == name:
			return engine.ConflictCode(api.CodeUSBInUse, "the device %s is already attached to machine %q", usbhost.ID(d), name)
		case h.Machine != "":
			return engine.ConflictCode(api.CodeUSBInUse, "the device %s is attached to machine %q of environment %q: detach it there first (`wei usb detach`)", usbhost.ID(d), h.Machine, h.Environment)
		default:
			return engine.ConflictCode(api.CodeUSBInUse, "the device %s is passed to the Incus instance %q, which is not a machine of wei's, and is not changed here", usbhost.ID(d), h.Instance)
		}
	}
	return nil
}

func usbEntryIDs(inst *iapi.Instance) []string {
	list, _ := machine.USBEntries(inst)
	ids := make([]string, len(list))
	for i, u := range list {
		ids[i] = u.ID
	}
	return ids
}

// usbUpdate reads the instance with its ETag, lets change edit the writable copy, and writes it back, again when someone changed it between
// (the same as VolumeApply). An instance that is gone is a Conflict.
func (e *Engine) usbUpdate(ctx context.Context, instName string, change func(put *iapi.InstancePut, cur *iapi.InstanceFull) error) error {
	for attempt := 0; ; attempt++ {
		cur, etag, err := e.o.Incus.GetInstance(ctx, instName)
		if err != nil {
			if incus.IsNotFound(err) {
				return engine.Conflict("the machine's instance is gone")
			}
			return wrap(err)
		}
		if !machine.IsManaged(&cur.Instance) {
			return engine.Conflict("the instance %s is not a machine of wei's", instName)
		}
		put := cur.Writable()
		put.Config = maps.Clone(put.Config)
		if put.Config == nil {
			put.Config = map[string]string{}
		}
		put.Devices = cloneDevices(put.Devices)
		if err := change(&put, cur); err != nil {
			return err
		}
		if err := e.o.Incus.UpdateInstance(ctx, instName, put, etag); err != nil {
			if incus.IsConflict(err) && attempt < 4 {
				continue
			}
			return wrap(usbIncusError(err))
		}
		e.refresh(ctx, instName)
		return nil
	}
}

// usbIncusError makes Incus's refusal of a device readable, and keeps its text short and clean (it may name host paths).
func usbIncusError(err error) error {
	if err == nil || incus.IsUnavailable(err) {
		return err
	}
	return engine.Conflict("Incus did not accept the change: %s", usbhost.Text(firstLine(err.Error())))
}

// USBDetach implements engine.USB.
func (e *Engine) USBDetach(ctx context.Context, env, name, device, by string) (api.USBAttachment, error) {
	if err := e.requireReady(); err != nil {
		return api.USBAttachment{}, err
	}
	if err := e.usbOn(); err != nil {
		return api.USBAttachment{}, err
	}
	usbMu.Lock()
	defer usbMu.Unlock()
	instName := machine.InstanceName(env, name)
	inst := e.instanceFor(env, name)
	if inst == nil {
		return api.USBAttachment{}, engine.NotFound("machine %q has no USB device %s", name, device)
	}
	var gone machine.USBEntry
	err := e.usbUpdate(ctx, instName, func(put *iapi.InstancePut, cur *iapi.InstanceFull) error {
		entries, _ := machine.USBEntries(&cur.Instance)
		u, err := usbFind(entries, device, name)
		if err != nil {
			return err
		}
		gone = u
		delete(put.Devices, machine.USBDeviceName(u.ID))
		delete(put.Config, machine.USBKey(u.ID))
		return nil
	})
	if err != nil {
		return api.USBAttachment{}, err
	}
	e.o.Changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeUSB, Action: api.ChangeUSBDetach, Subject: gone.Record.VendorID + ":" + gone.Record.ProductID,
		Machines: []string{name}, By: by, Outcome: api.OutcomeOK, Detail: gone.Record.Product})
	return gone.Attachment(), nil
}

// usbFind picks the attachment a person named: its ID, its ids when the machine has one such, or the bus and address it was matched by.
func usbFind(entries []machine.USBEntry, device, name string) (machine.USBEntry, error) {
	for _, u := range entries {
		if u.ID == device {
			return u, nil
		}
	}
	t, ok := api.ParseUSBTarget(device)
	var found []machine.USBEntry
	if ok {
		for _, u := range entries {
			if t.ByAddress && u.Record.Bus == t.Bus && u.Record.Address == t.Address ||
				!t.ByAddress && u.Record.VendorID == t.VendorID && u.Record.ProductID == t.ProductID {
				found = append(found, u)
			}
		}
	}
	switch len(found) {
	case 0:
		return machine.USBEntry{}, engine.NotFound("machine %q has no USB device %s", name, device)
	case 1:
		return found[0], nil
	}
	ids := make([]string, len(found))
	for i, u := range found {
		ids[i] = u.ID
	}
	return machine.USBEntry{}, engine.ConflictCode(api.CodeUSBAmbiguous, "machine %q has %d devices that match %s (%s): name one by its id", name, len(found), device, strings.Join(ids, ", "))
}

// usbStartCheck is part of the last look before a machine starts: a machine that is isolated, and has USB devices, is not started unless the daemon
// allows that (it was isolated after the device was attached).
func (e *Engine) usbStartCheck(inst *iapi.InstanceFull, have api.Isolation) error {
	if have.Rank() == 0 || e.o.Config.USB.AllowIsolated || !e.o.Config.USB.On() {
		return nil
	}
	if ids := usbEntryIDs(&inst.Instance); len(ids) > 0 {
		return fmt.Errorf("the machine is isolated (%s) and has USB devices attached (%s), which would give it a way out that egress does not see; detach them (`wei usb detach`) or set usb.allow_isolated; refusing to start it", have, strings.Join(ids, ", "))
	}
	return nil
}

// usbSyncSpec is what `up` does about USB: the devices that a Vagrantfile wished are attached (when the daemon honors them), those it
// no longer wishes are detached, and devices of an instance that was copied are taken off. A device that can't be attached is a note in the
// operation's log, never a failure of `up`: it can be a device that is not plugged in. A person's attachments are never touched.
func (m *mc) usbSyncSpec(ctx context.Context, spec api.MachineSpec) {
	e := m.e
	if !e.o.Config.USB.On() {
		return
	}
	wanted := spec.USB
	if !e.o.Config.USB.SpecHonored() {
		wanted = nil
	}
	cur := e.instanceFor(m.env, m.name)
	if cur == nil {
		return
	}
	if entries, foreign := machine.USBEntries(&cur.Instance); len(foreign) == 0 && len(wanted) == 0 && !slices.ContainsFunc(entries, func(u machine.USBEntry) bool { return u.Record.By == api.USBByVagrantfile }) {
		return
	}
	usbMu.Lock()
	defer usbMu.Unlock()
	var host []iapi.ResourcesUSBDevice
	var all []iapi.Instance
	if len(wanted) > 0 {
		var err error
		if host, err = m.e.usbList(ctx); err != nil {
			m.step("USB: can't read the host's devices (%v); the Vagrantfile's USB devices are not attached", firstLine(err.Error()))
			wanted = nil
		} else if all, err = m.incus().ListInstancesLight(ctx); err != nil {
			wanted = nil
		}
	}
	type add struct {
		id  string
		rec machine.USBRecord
	}
	var adds []add
	for _, w := range wanted {
		id := machine.USBAttachmentID(w.VendorID, w.ProductID, w.Serial, 0, 0)
		var present []iapi.ResourcesUSBDevice
		for _, d := range host {
			if d.VendorID == w.VendorID && d.ProductID == w.ProductID && (w.Serial == "" || d.Serial == w.Serial) {
				present = append(present, d)
			}
		}
		rec := machine.USBRecord{By: api.USBByVagrantfile, At: time.Now().UTC().Truncate(time.Second), VendorID: w.VendorID, ProductID: w.ProductID, Serial: w.Serial}
		who := w.VendorID + ":" + w.ProductID
		switch {
		case len(present) > 1 && w.Serial == "":
			m.step("USB %s: %d devices of the host have these ids; add serial: to the Vagrantfile's line to pick one. Not attached", who, len(present))
			continue
		case len(present) > 1:
			m.step("USB %s (serial %s): %d devices of the host have them. Not attached", who, w.Serial, len(present))
			continue
		case len(present) == 1:
			d := present[0]
			if why := usbhost.Refusal(d, e.o.Config.USB); why != "" {
				m.step("USB %s can't be attached: it is %s", who, why)
				_ = e.usbRefuse(m.env, m.name, who, api.USBByVagrantfile, engine.ConflictCode(api.CodeUSBRefused, "the device %s can't be attached: it is %s", who, why))
				continue
			}
			if err := e.usbCheckFree(d, all, m.env, m.name, id); err != nil {
				var ee *engine.Error
				if errors.As(err, &ee) && ee.Code == api.CodeUSBInUse && strings.Contains(ee.Message, "already attached to machine \""+m.name+"\"") {
					// This machine has it already (the wish kept from an earlier `up`).
				} else {
					m.step("USB %s not attached: %s", who, err.Error())
					continue
				}
			}
			rec.Vendor, rec.Product = usbhost.Text(d.Vendor), usbhost.Text(d.Product)
		default:
			if why := usbhost.Listed(w.VendorID, w.ProductID, e.o.Config.USB); why != "" {
				m.step("USB %s is not attached: it is %s", who, why)
				continue
			}
		}
		adds = append(adds, add{id, rec})
	}
	if iso := usbIsolation(&cur.Instance); iso.Rank() > 0 && !e.o.Config.USB.AllowIsolated && len(adds) > 0 {
		m.step("USB: the machine is isolated (%s), so the Vagrantfile's USB devices are not attached (usb.allow_isolated)", iso)
		adds = nil
	}
	var removed, added []string
	err := e.usbUpdate(ctx, m.inst, func(put *iapi.InstancePut, c *iapi.InstanceFull) error {
		removed, added = nil, nil
		entries, foreign := machine.USBEntries(&c.Instance)
		for _, id := range foreign {
			delete(put.Devices, machine.USBDeviceName(id))
			delete(put.Config, machine.USBKey(id))
			removed = append(removed, id+" (it came with a copy of another instance)")
		}
		want := map[string]bool{}
		for _, a := range adds {
			want[a.id] = true
		}
		for _, wsp := range wanted {
			want[machine.USBAttachmentID(wsp.VendorID, wsp.ProductID, wsp.Serial, 0, 0)] = true
		}
		for _, u := range entries {
			if u.Record.By == api.USBByVagrantfile && !want[u.ID] {
				delete(put.Devices, machine.USBDeviceName(u.ID))
				delete(put.Config, machine.USBKey(u.ID))
				removed = append(removed, u.Record.VendorID+":"+u.Record.ProductID)
			}
		}
		have := map[string]bool{}
		for _, u := range entries {
			have[u.ID] = true
		}
		for _, a := range adds {
			if have[a.id] {
				continue
			}
			if len(entries)-len(removed)+len(added) >= api.MaxUSBPerMachine {
				break
			}
			a.rec.UUID = machine.InstanceUUID(c.Config)
			if put.Devices == nil {
				put.Devices = map[string]map[string]string{}
			}
			put.Devices[machine.USBDeviceName(a.id)] = machine.USBDeviceConfig(a.rec)
			put.Config[machine.USBKey(a.id)] = machine.Encode(a.rec)
			added = append(added, a.rec.VendorID+":"+a.rec.ProductID)
		}
		return nil
	})
	if err != nil {
		m.step("USB: could not change the machine's devices: %v", firstLine(err.Error()))
		return
	}
	for _, s := range added {
		m.step("USB %s attached, as the Vagrantfile says", s)
		e.o.Changes.Add(api.ChangeEntry{Environment: m.env, Kind: api.ChangeUSB, Action: api.ChangeUSBAttach, Subject: s, Machines: []string{m.name},
			By: api.USBByVagrantfile, Outcome: api.OutcomeOK})
	}
	for _, s := range removed {
		m.step("USB %s detached: the Vagrantfile no longer says it", s)
		subject, _, _ := strings.Cut(s, " ")
		e.o.Changes.Add(api.ChangeEntry{Environment: m.env, Kind: api.ChangeUSB, Action: api.ChangeUSBDetach, Subject: subject, Machines: []string{m.name},
			By: api.USBByVagrantfile, Outcome: api.OutcomeOK})
	}
}

// usbNoteDestroyed writes the detach lines of a machine that is being destroyed: Incus deletes the devices with the instance.
func (e *Engine) usbNoteDestroyed(env, name string, inst *iapi.InstanceFull) {
	entries, _ := machine.USBEntries(&inst.Instance)
	for _, u := range entries {
		e.o.Changes.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeUSB, Action: api.ChangeUSBDetach, Subject: u.Record.VendorID + ":" + u.Record.ProductID,
			Machines: []string{name}, By: "daemon", Outcome: api.OutcomeOK, Detail: "the machine was destroyed"})
	}
}
