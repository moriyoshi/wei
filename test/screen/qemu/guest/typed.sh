#!/bin/sh
# Reports each line typed into the terminal on the serial port, so a test can read what the guest received;
# a line starting with "clip " puts the rest on the X clipboard.
echo "type here"
while IFS= read -r line; do
	printf 'LINE:%s\n' "$line" > /dev/ttyS0
	case "$line" in
	"run "*) DISPLAY=:0 sh -c "${line#run }" 2>&1 | sed 's/^/OUT: /' > /dev/ttyS0 ;; # for diagnosing: run a command, output on serial
	"clip "*) printf %s "${line#clip }" | xclip -selection clipboard ;;
	esac
done
