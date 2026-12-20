#!/bin/sh
# What the agent side looks like, on the serial port, to read when a test says the agent did not connect
# or the guest did not resize: once after boot, then each time the screen size changes.
sleep 25
# everything the agent daemon and the X session say from now on
journalctl -f -o cat -u spice-vdagentd -u screen-x 2>&1 | sed 's/^/J: /' > /dev/ttyS0 &
{
	echo "DIAG ports: $(ls /dev/virtio-ports 2>&1 | tr '\n' ' ')"
	echo "DIAG vdagentd: $(systemctl is-active spice-vdagentd 2>&1) socket: $(systemctl is-active spice-vdagentd.socket 2>&1)"
	echo "DIAG procs: $(pgrep -a spice 2>&1 | tr '\n' ';')"
	journalctl -u spice-vdagentd --no-pager -n 8 2>&1 | sed 's/^/DIAG journal: /'
} > /dev/ttyS0
last=
while sleep 5; do
	now=$(DISPLAY=:0 xrandr 2>&1 | head -3 | tr '\n' ';')
	if [ "$now" != "$last" ]; then
		echo "DIAG xrandr: $now" > /dev/ttyS0
		journalctl -u screen-x -u spice-vdagentd --no-pager -n 6 2>&1 | sed 's/^/DIAG log: /' > /dev/ttyS0
	fi
	last=$now
done
