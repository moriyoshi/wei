package machine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	provapi "github.com/moriyoshi/wei/api"
)

// USB attachments (docs/usb.md): a device of the host that a person (or a Vagrantfile) gave a machine. Each is an Incus `usb` device of
// the instance, named provapi.USBDevicePrefix + ID, and a record under the instance's config key provapi.USBKeyPrefix + ID. The record
// carries the instance's volatile.uuid, so that an instance copied from one of ours does not pass the host's device on.

// USBRecord is the JSON value of the record key.
type USBRecord struct {
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	UUID      string    `json:"uuid"`
	VendorID  string    `json:"vendor_id"`
	ProductID string    `json:"product_id"`
	Vendor    string    `json:"vendor,omitempty"`
	Product   string    `json:"product,omitempty"`
	Serial    string    `json:"serial,omitempty"`
	// Bus and Address are set when the device is matched by its place.
	Bus     int `json:"bus,omitempty"`
	Address int `json:"address,omitempty"`
}

// InstanceUUID is the id Incus gave the instance when it was made: another for one made again under the same name.
func InstanceUUID(cfg map[string]string) string { return cfg["volatile.uuid"] }

// USBAttachmentID is the ID of an attachment: the ids and six hexadecimal digits of a hash of what tells twins apart (the serial number,
// or else the bus and the address).
func USBAttachmentID(vendor, product, serial string, bus, addr int) string {
	key := "serial:" + serial
	if serial == "" || bus != 0 || addr != 0 {
		key += fmt.Sprintf("/place:%d-%d", bus, addr)
	}
	sum := sha256.Sum256([]byte(key))
	return vendor + "-" + product + "-" + hex.EncodeToString(sum[:3])
}

// USBDeviceName is the name of the Incus device of an attachment.
func USBDeviceName(id string) string { return provapi.USBDevicePrefix + id }

// USBKey is the config key of an attachment's record.
func USBKey(id string) string { return provapi.USBKeyPrefix + id }

// USBDeviceConfig is the Incus device for a record. `required` is false: a machine starts without the device. The device has the ids and
// whichever of the serial number and the place pin it to the device the person chose.
func USBDeviceConfig(r USBRecord) map[string]string {
	d := map[string]string{"type": "usb", "vendorid": r.VendorID, "productid": r.ProductID, "required": "false"}
	if r.Serial != "" {
		d["serial"] = r.Serial
	}
	if r.Bus != 0 || r.Address != 0 {
		d["busnum"], d["devnum"] = strconv.Itoa(r.Bus), strconv.Itoa(r.Address)
	}
	return d
}

// USBEntries lists the attachments an instance has that are ours and its own: a device named with the prefix, of type usb, with a record
// whose uuid is the instance's. The second result lists the ids of devices that have a record of another instance (a copy), which are
// not attachments and are taken off at the next `up`.
func USBEntries(inst *iapi.Instance) (list []USBEntry, foreign []string) {
	uuid := InstanceUUID(inst.Config)
	for name, d := range inst.Devices {
		if !strings.HasPrefix(name, provapi.USBDevicePrefix) || d["type"] != "usb" {
			continue
		}
		id := strings.TrimPrefix(name, provapi.USBDevicePrefix)
		var rec USBRecord
		if !Decode(inst.Config, USBKey(id), &rec) {
			continue // somebody else's device that has our prefix: left alone, and not shown
		}
		if rec.UUID != uuid {
			foreign = append(foreign, id)
			continue
		}
		list = append(list, USBEntry{ID: id, Record: rec, Device: d})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	sort.Strings(foreign)
	return list, foreign
}

// USBEntry is one attachment of an instance.
type USBEntry struct {
	ID     string
	Record USBRecord
	Device map[string]string
}

// Attachment is the API form of the entry.
func (u USBEntry) Attachment() provapi.USBAttachment {
	return provapi.USBAttachment{ID: u.ID, VendorID: u.Record.VendorID, ProductID: u.Record.ProductID, Vendor: u.Record.Vendor, Product: u.Record.Product,
		Serial: u.Record.Serial, Bus: u.Record.Bus, Address: u.Record.Address, By: u.Record.By, At: u.Record.At}
}

// USBMatches is how Incus takes a `usb` device to match a host device: every key that is set must equal the host's (an entry with no
// ids takes every device), and `attached: false` matches none.
func USBMatches(dev map[string]string, d iapi.ResourcesUSBDevice) bool {
	switch strings.ToLower(dev["attached"]) {
	case "", "true", "1", "yes", "on":
	default:
		return false
	}
	return (dev["vendorid"] == "" || dev["vendorid"] == d.VendorID) &&
		(dev["productid"] == "" || dev["productid"] == d.ProductID) &&
		(dev["serial"] == "" || dev["serial"] == d.Serial) &&
		(dev["busnum"] == "" || dev["busnum"] == strconv.FormatUint(d.BusAddress, 10)) &&
		(dev["devnum"] == "" || dev["devnum"] == strconv.FormatUint(d.DeviceAddress, 10))
}
