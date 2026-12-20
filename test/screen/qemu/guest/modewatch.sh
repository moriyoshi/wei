#!/bin/sh
# What a desktop environment does and spice-vdagent leaves to it: spice-vdagent answers a resize by adding a
# mode of the asked size to the output and marking it preferred; the desktop's display settings then switch to
# the preferred mode. This stands in for that, so a plain X server follows resize requests too.
while sleep 1; do
	out=$(xrandr 2>/dev/null)
	cur=$(echo "$out" | sed -n 's/.*current \([0-9]*\) x \([0-9]*\),.*/\1x\2/p' | head -n 1)
	pref=$(echo "$out" | awk '/^ +[0-9]+x[0-9]+ .*\+/ {print $1; exit}')
	if [ -n "$pref" ] && [ "$cur" != "$pref" ]; then
		name=$(echo "$out" | awk '/ connected/ {print $1; exit}')
		[ -n "$name" ] && xrandr --output "$name" --mode "$pref"
	fi
done
