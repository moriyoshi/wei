#!/bin/sh
# Runs the guest: run-qemu.sh text|x [jp]. SPICE listens on 127.0.0.1:5931 with no ticket, as Incus's does.
# The serial port goes to /qemu-out/serial.log, the monitor to /qemu-out/monitor.sock.
set -eu
mode=${1:-text}
map=${2:-us}
# the root disk is a throwaway layer over the image's, so a run never changes the image
rm -f /qemu-out/serial.log /qemu-out/overlay.qcow2
qemu-img create -q -f qcow2 -b /guest/root.img -F raw /qemu-out/overlay.qcow2
exec qemu-system-x86_64 -machine q35 -accel tcg,thread=multi -cpu max -smp 2 -m "${QEMU_MEM:-2048}" -nodefaults \
	-kernel /guest/vmlinuz -initrd /guest/initrd.img \
	-append "root=/dev/vda rw console=tty0 console=ttyS0 quiet screen=$mode keymap=$map systemd.show_status=0" \
	-drive file=/qemu-out/overlay.qcow2,if=none,id=root,format=qcow2,cache=unsafe -device virtio-blk-pci,drive=root \
	-device virtio-vga \
	-spice addr=127.0.0.1,port=5931,disable-ticketing=on \
	-device virtio-serial-pci -chardev spicevmc,id=vdagent,name=vdagent -device virtserialport,chardev=vdagent,name=com.redhat.spice.0 \
	-device virtio-keyboard-pci -device virtio-tablet-pci \
	-serial file:/qemu-out/serial.log \
	-monitor unix:/qemu-out/monitor.sock,server,nowait \
	-display none -no-reboot
