#!/bin/sh
# Reports the X clipboard on the serial port each time it changes, so a test can read what the browser put there.
last=
while sleep 1; do
	now=$(xclip -selection clipboard -o 2>/dev/null | tr '\n' '~')
	if [ "$now" != "$last" ] && [ -n "$now" ]; then
		printf 'CLIP:%s\n' "$now" > /dev/ttyS0
	fi
	last=$now
done
