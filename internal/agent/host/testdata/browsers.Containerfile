# The apps image plus the two browsers whose use of the display is checked
# (TestPodmanDesktopToolkits). They are large: only that test builds this.
ARG BASE
FROM ${BASE}
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends firefox-esr chromium >/dev/null \
 && apt-get clean && rm -rf /var/lib/apt/lists/*
