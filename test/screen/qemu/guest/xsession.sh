#!/bin/sh
# Waits for the display device, then runs X on it.
for i in $(seq 1 90); do [ -e /dev/dri/card0 ] && break; sleep 1; done
exec xinit /root/.xinitrc -- /usr/bin/X :0 vt7 -nolisten tcp -noreset
