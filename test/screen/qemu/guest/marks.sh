#!/bin/sh
# Says on the serial port that the guest is up, and which flavour it is.
for p in $(cat /proc/cmdline); do
	case "$p" in
	screen=*) mode=${p#screen=} ;;
	esac
done
echo "GUEST-UP mode=${mode:-text}" > /dev/ttyS0
