# The browsers image plus programs with a plain text entry that tell what is in
# it: zenity (GTK 4) prints the entry when Enter is pressed, yad is GTK 3
# (TestPodmanIMEBursts). They are small.
ARG BASE
FROM ${BASE}
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends zenity yad >/dev/null \
 && apt-get clean && rm -rf /var/lib/apt/lists/*
