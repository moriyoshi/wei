# The systemd desktop image plus an X server that draws nowhere and programs that
# open a window on it: the "machine's own screen" of TestPodmanConsoleLaunch
# (a session of a user on :9, which the agent starts programs in).
ARG BASE
FROM ${BASE}
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends xvfb xauth x11-utils xterm >/dev/null \
 && apt-get clean && rm -rf /var/lib/apt/lists/*
