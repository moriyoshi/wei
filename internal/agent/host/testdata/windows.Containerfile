# The browsers image plus a GTK 4 text editor and Python with GTK 4 for a small
# program of our own (testdata/unsaved.py) that makes a real dialog window and
# a child window that does not block its parent (TestPodmanDesktopWindows).
ARG BASE
FROM ${BASE}
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends gnome-text-editor python3-gi gir1.2-gtk-4.0 >/dev/null \
 && apt-get clean && rm -rf /var/lib/apt/lists/*
