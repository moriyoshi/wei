#!/bin/sh
# Turns the container's file system into /out/vmlinuz, /out/initrd.img and /out/root.img (an ext4 image).
set -eu

# automatic login of root on the first console, for the text flavour
mkdir -p /etc/systemd/system/getty@tty1.service.d
cat > /etc/systemd/system/getty@tty1.service.d/autologin.conf <<'EOT'
[Service]
ExecStart=
ExecStart=-/sbin/agetty --autologin root --noclear %I linux
EOT
passwd -d root
echo screen-guest > /etc/hostname
# a login shell that tells the serial port it is up, and has a plain prompt
cat > /root/.bash_profile <<'EOT'
PS1='guest# '
echo "SHELL-UP" > /dev/ttyS0
EOT

# the agent's user process is started by X's session script, not by a login: the daemon must not insist on one
echo 'SPICE_VDAGENTD_EXTRA_ARGS="-X -d"' > /etc/default/spice-vdagentd

for f in xsession.sh typed.sh marks.sh clipwatch.sh diag.sh modewatch.sh; do install -m 755 "/guest/$f" "/usr/local/bin/$f"; done
install -m 755 /guest/xinitrc /root/.xinitrc
for u in screen-x screen-marks; do
	install -m 644 "/guest/$u.service" "/etc/systemd/system/$u.service"
	mkdir -p /etc/systemd/system/multi-user.target.wants
	ln -sf "/etc/systemd/system/$u.service" "/etc/systemd/system/multi-user.target.wants/$u.service"
done
# nothing that wants the network or a clock
systemctl mask systemd-networkd-wait-online.service systemd-timesyncd.service apt-daily.timer apt-daily-upgrade.timer dpkg-db-backup.timer e2scrub_all.timer fstrim.timer 2>/dev/null || true

rm -rf /var/cache/apt /usr/share/doc /usr/share/man /usr/share/info /var/lib/apt/lists

mkdir -p /out /rootfs
cp "$(ls /boot/vmlinuz-* | head -n 1)" /out/vmlinuz
cp "$(ls /boot/initrd.img-* | head -n 1)" /out/initrd.img
tar -c --one-file-system --exclude=./rootfs --exclude=./out --exclude=./guest --exclude=./boot -C / -f - . | tar -x -C /rootfs
mkdir -p /rootfs/proc /rootfs/sys /rootfs/dev /rootfs/run /rootfs/tmp /rootfs/boot
mke2fs -q -t ext4 -L root -d /rootfs -E root_owner=0:0 /out/root.img 1400M
ls -l /out
