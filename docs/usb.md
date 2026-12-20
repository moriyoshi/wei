# USB devices

A USB device that is plugged into the computer wei runs on can be given to one of your machines: a development board you flash, a serial adapter,
a hardware key under test, a phone for `adb`. It appears in the machine as if it were plugged into it, and goes back to the host when you take it
off. Incus does the work (its `usb` device, with hot plugging); wei lists what the host has, checks the request and writes down what it did.

A person does this, from the command line (`wei usb`), the API or the web UI ([In the web UI](#in-the-web-ui)). A program in a machine, an AI client
and a Vagrantfile cannot take a device from the host, with one exception that you turn on yourself ([A Vagrantfile](#a-vagrantfile)).

## On Windows with WSL

The distribution sees the devices that Windows hands to it with [usbipd-win](https://learn.microsoft.com/windows/wsl/connect-usb). Do that first, in
a Windows terminal as administrator:

```
usbipd list
usbipd bind --busid 4-4
usbipd attach --wsl --busid 4-4
```

`wei usb list` then shows the device. wei does nothing on the Windows side. While the device is attached to a machine, it is not usable in Windows
or in other programs of the distribution (a virtual machine takes the whole device; a container takes it too, in practice, as the programs that
had it keep it until they let go).

## Look, attach, detach

```sh
wei usb                       # the devices of the host (the same as wei usb list)
wei usb attach web 1-3        # give the machine "web" the device at bus 1, address 3
wei usb status                # what each machine has
wei usb detach web 1-3        # take it off again
```

`wei usb list` shows each device by its place (`1-3`: bus 1, address 3), its ids (`0483:df11`), its name and speed, and says whether it can be
attached, and which machine has it. The place changes when you plug the device into another port. You may give the ids instead
(`wei usb attach web 0483:df11`) when only one device of the host has them; with two (twin adapters of one make), the command refuses and names
the places. With `--machine-readable`, one line per device.

Attach and detach work on a machine that is stopped, running or paused: a running machine has the device at once, a stopped one when it starts. A
device that is not plugged in when the machine starts does not stop it: the machine gets the device when it is plugged in.

A **container** gets the device's node (`/dev/bus/usb/BBB/DDD`), which programs that talk to USB directly use (`libusb`, `adb`, `dfu-util`,
`openocd`). A device that needs a driver of the kernel to be useful, such as a serial adapter that becomes `/dev/ttyUSB0`, is not made available
this way: the driver is the host's. For that, pass the device node on with Incus's `unix-char` or `unix-hotplug` devices, in an
`incus` command of your own, or use a virtual machine.
A **virtual machine** gets the whole device: it vanishes from the host while the machine has it.

How wei finds the device again: by its ids (`0483:df11`), and by its serial number too when the device has one. The serial number is read from the
host's own USB tree (`/sys/bus/usb/devices`), because Incus's resources list leaves it empty. A device number such as `1-3` is not kept: the kernel gives
a device a new one every time it is plugged in, so a machine that has a device gets it again at once when you unplug it and plug it in again (also into another
port). Only **twins**, two devices with the same ids and serial number (or none), are kept apart by their place, and the attachment of a twin then ends when
you plug it into another port (`wei usb status` says the device is not plugged in now). Plug in a second device with the same ids as one that a machine has,
and Incus gives it to that machine too: attach the twins by place from the start, or use a `serial`. The serial number is shown to you and kept in the instance; it
is never written to the change log. The vendor's name is empty for most devices (Incus takes it from a table of its own), and Linux's root hubs are not listed at all.

## In the web UI

A machine's **Settings** tab has a **USB devices** section, below the volumes. It is in Settings and not in the Overview because attaching and
detaching are acts on the running machine, as mounting a volume is, and the Overview only reads out what the machine is. The Overview has one row
for it, **USB**, that says how many devices the machine has and links to the section (the row is there only when the machine has one).

![The Settings tab of the machine web, scrolled to its USB devices section: a table with one attached device, a CP210x UART Bridge by Silicon Labs, its ids, serial number and when it was attached, a Plugged in badge that says Yes, and a Detach button; an Attach a device button is at the top right of the section.](images/web-ui/machine-usb.png)

*The USB devices section of a machine that has a serial adapter.*

The table lists what the machine has: the device's name, its vendor and product ids and its serial number, when it was attached and by whom (a person, or
the Vagrantfile), and **Plugged in**, which says whether the computer has a matching device now. A device that was unplugged stays on the list as
*Not now*, and the machine gets it again when it is plugged back in ([What survives](#what-survives)). **Detach...** asks first and gives the device
back to the computer.

**Attach a device...** opens a list of the computer's devices. Each has its name, ids, serial number, port, speed and what it is (its interface
classes), and who has it if someone does. The list is asked for again every few seconds while the window is open, so a device you plug in shows up in it.

![The Attach a USB device window: a list of the computer's devices with a radio button each; a security key, a firmware-update device and a serial converter can be chosen; the adapter the machine has already, a hub, a keyboard and a device that the rules deny each say why they can't, and a phone says it is in use by another machine.](images/web-ui/machine-usb-attach.png)

*The window of Attach a device. A device that can't be chosen says why under its name.*

What is refused is said where you look, and in the daemon's own words:

- **USB is off in the daemon** (`usb.enabled`): the section says so and **Attach a device...** stays off, with the daemon's sentence beside it.
- **The machine is isolated** from its peers or from everything, and `usb.allow_isolated` is off: the button is off, with the reason.
- **A device can't be attached**: a hub, a keyboard or other input device (a device like those would take over the host), or one that
  `usb.deny` or `usb.spec` refuses. It is in the list, greyed, with the reason, so that you can see why.
- **Another machine has it**: the list says which one and that you have to detach it there first.
- **The daemon refuses at the press** (the device was plugged out or in again since the list, or two devices matched): the window stays open and shows what the
  daemon said, and the list is asked for again.

The section follows the machine: a device attached or detached by the command line or another window shows up without a reload.

## What is refused

Every refusal names what is wrong.

| What | Why |
|---|---|
| A device that another machine has, here or in another environment | One device, one machine. The refusal names the machine; detach it there first. A device that an Incus instance of yours (not a machine of wei's) passes in is refused the same way, naming the instance, and is never changed. |
| A hub, and the Linux root hubs | Giving the host's hub away takes every device behind it. |
| A keyboard or a mouse (a USB boot keyboard or mouse) | The host's own input devices can not be told from a spare one, and a keyboard that vanishes is a lock-out. |
| A machine with isolation (`peers` or `alone`, [egress.md](egress.md)) | A USB network adapter would give it a way out that egress does not see. A machine that has USB devices and becomes isolated is not started until they are detached. The setting `usb.allow_isolated` lifts this. |
| A device the settings do not allow | `usb.deny` lists devices to refuse; when `usb.allow` is not empty, every device it does not list is refused. |
| More than 8 devices on a machine | The limit is ours. A virtual machine may take fewer, and Incus says so. |
| A device that is no longer the one you chose | `wei usb attach` of a place whose device changed since you looked (plugged out and in) says so; look at the list again. |

wei can not tell whether the host itself is using a device (a mounted disk, a console): the list shows each device's class so that you notice a
storage device. Do not give a machine the disk your system is on.

## What survives

- The machine's stopping and starting, `reload`, and a restart of the daemon: the device stays attached.
- **A destroy** takes every device off (the log says so) and **a machine made again has none**: an attachment belongs to the instance, not to the
  name. Attach it again.
- A snapshot taken while a machine had a device brings it back when the snapshot is restored, even if you detached it since or another machine has it
  now. `wei usb list` then shows the device as held by two machines; detach it from the one that should not have it. (This is not repaired by
  the daemon yet.)

## A Vagrantfile

```ruby
config.vm.provider :incus do |i|
  i.usb vendor: "0483", product: "df11"                       # a device of the host: the ids as `lsusb` shows them
  i.usb vendor: "10c4", product: "ea60", serial: "0001"       # with several of one make: its serial number
end
```

A Vagrantfile is kept in version control and shared, and a device is the host's, so the daemon **refuses a Vagrantfile that names a USB device**
(naming `/machines/0/usb`) unless its configuration says `usb: spec: honor` ([configuration.md](configuration.md#usb)). With `honor`,
`wei up` attaches each device that the host has and the rules allow, says in its output what it can not (two devices with these ids and no `serial`,
a device another machine has, a hub), and detaches what the Vagrantfile no longer names. A device that is not plugged in is attached and goes into
the machine when it is plugged in. What a person attached with `wei usb attach` is never taken off by the Vagrantfile.

## The change log

`wei changes --kind usb` lists attach, detach and refusals: who (a person, a Vagrantfile, the daemon), which machine, the device's ids and name, and the
reason of a refusal. It has no serial number.

## Settings

See [configuration.md](configuration.md#usb): `usb.enabled`, `usb.spec`, `usb.allow_isolated`, `usb.allow` and `usb.deny`.

## Limits

- Tested against a fake Incus (and the in-memory engine of the end-to-end tests), and once on a real Incus 7.7 with a **container** and a **simulated** device (a program
  that plays a USB device through the kernel's `vhci_hcd`, which Incus sees as any host device): list, attach, the node in the machine, a program talking to the device, detach,
  unplug and plug again, restart of the machine and of the daemon, destroy, and each refusal. A virtual machine and a real device have not been tried.
- **Incus's list of the host's USB devices is up to 10 seconds old** (Incus keeps it for that long). A device you have just plugged in may be missing from `wei usb list` for that time, and
  `wei usb attach` of it says so (`the host has no USB device ...`); a device you have just unplugged may still be listed. Wait and ask again. A machine that already has the device
  is not affected: Incus passes it in at once when it is plugged in.
- The web UI asks the daemon for the computer's devices every few seconds while its attach window is open, because the daemon sends no event when a
  device is plugged in or out. A machine's own list is current at once.
- No USB over the network yet (the browser's WebUSB, or SPICE's usbredir): the daemon has the server half for virtual machines (the `usb-redirects` routes of the API), but the web UI has no page for it, so there is nothing to use from the browser yet. (A machine takes up to three such devices. They share one connection to the machine's console with its screen viewer, so a device and the viewer can be in use together: opening the screen does not end a device, redirecting a device does not close the viewer, and taking the screen over from another viewer leaves the devices. They end together only when the machine stops.) And no devices of your own computer when the daemon runs elsewhere: only the devices
  of the computer the daemon runs on.
