# The systemd test image plus what a desktop needs: foot, a session bus and
# logind (so that /run/user/UID exists and is managed by systemd while a
# desktop runs, which the desktop must not disturb).
FROM localhost/wei-agent-test-systemd
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends foot gtk-4-examples dbus-daemon dbus-bin dbus-user-session libpam-systemd fonts-dejavu-core procps >/dev/null && apt-get clean
