# Graphical programs for the desktop tests: foot, GTK 3 and 4 demos, a Qt 6
# example with line edits, wl-clipboard, a session bus and fonts that cover
# Japanese. No browsers: they are large and not needed to test the desktop.
FROM docker.io/library/debian:trixie
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends \
    foot gtk-3-examples gtk-4-examples qt6-wayland qt6-base-examples \
    wl-clipboard dbus-daemon dbus-bin procps openssh-server openssh-client libgl1-mesa-dri libegl1 \
    fonts-dejavu-core fonts-noto-cjk adwaita-icon-theme ca-certificates >/dev/null \
 && apt-get clean && rm -rf /var/lib/apt/lists/*
