#!/bin/bash
# Builds the test environment's image and starts it: a rootless podman
# container with systemd, a pinned Incus and the wei package. It
# runs no tests; wei-e2e (make e2e-podman) copies itself and the
# scenarios in and runs them. Use this directly to get a shell in it.
#
#   test/incus/run.sh [options]        boot (or reuse) the environment, install
#                                      the scripts, print the capabilities and
#                                      leave it running
#
#   --reuse          use the environment that is already running: no boot, no
#                    image build; only the scripts are copied in again
#   --shell          boot (or reuse) the environment and open a shell in it
#   --down           stop and remove the environment
#   --clean-cache    remove the image cache volume
#   --help
#
# Environment:
#   DEB       the wei .deb to install   (default build/e2e/pkg/*.deb; make e2e-pkg builds it)
#   OUT       where logs go                         (default build/e2e/env)
#   INCUS_TEST_CONTAINER, INCUS_TEST_IMAGE   other names for the container and the image
#             (only names that start with wei-test- are ever used)
#
# Only objects named wei-test-* are ever created or removed:
#   container  wei-test-env      (rootless podman, --rm)
#   image      localhost/wei-test-env:latest
#   volume     wei-test-images   (Incus images, kept between runs)
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
OUT=${OUT:-$root/build/e2e/env}
# Another set of names can be given, so that a second environment does not replace this one.
CONTAINER=${INCUS_TEST_CONTAINER:-wei-test-env}
IMAGE=${INCUS_TEST_IMAGE:-localhost/wei-test-env:latest}
VOLUME=wei-test-images
GUEST_DIR=/opt/incus-test
LOG_DIR=/var/log/incus-test

die() { echo "run.sh: $*" >&2; exit 1; }
say() { echo "== $*" >&2; }
exists() { podman container exists "$CONTAINER" 2>/dev/null; }
running() { [ "$(podman inspect -f '{{.State.Running}}' "$CONTAINER" 2>/dev/null)" = true ]; }

reuse=0 shell=0 down=0 clean=0
while [ $# -gt 0 ]; do
    case $1 in
        --boot) shift ;;   # the default; accepted so that callers can say it
        --reuse) reuse=1; shift ;;
        --shell) shell=1; shift ;;
        --down) down=1; shift ;;
        --clean-cache) clean=1; shift ;;
        -h|--help) sed -n '2,/^set -uo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
        *) die "unknown option $1 (try --help)" ;;
    esac
done

case $CONTAINER:$IMAGE in
    wei-test-*:localhost/wei-test-*) ;;
    *) die "the container and image names must start with wei-test-" ;;
esac
command -v podman >/dev/null 2>&1 || die "podman is required"

if [ $down = 1 ] || [ $clean = 1 ]; then
    if [ $down = 1 ]; then
        if exists; then say "removing $CONTAINER"; podman rm -f -t 10 "$CONTAINER" >/dev/null; else say "$CONTAINER does not exist"; fi
    fi
    if [ $clean = 1 ]; then
        say "removing the volume $VOLUME"
        podman volume rm "$VOLUME" >/dev/null 2>&1 || say "no such volume (or it is in use)"
    fi
    exit 0
fi

start=$SECONDS
mkdir -p "$OUT"

# --- The image --------------------------------------------------------------
build_image() {
    local deb=$1 sum ctx w obi
    # The optional package wei-obi (OBI and its helper), if make e2e-pkg built one beside the wei package: the OBI scenarios need it.
    # shellcheck disable=SC2012
    obi=$(ls -t "$(dirname "$deb")"/wei-obi_*_amd64.deb 2>/dev/null | head -n 1 || true)
    # The key is the packages and the Containerfile, so that a change to any
    # (a tool added to the image) rebuilds it. internal/e2e/podman.go computes the same.
    sum=$(cat "$deb" ${obi:+"$obi"} "$here/Containerfile" | sha256sum | cut -d' ' -f1)
    # Rebuild only for a change; the pinned Incus layer is cached by podman.
    if [ "$(podman image inspect -f '{{index .Labels "wei-test.deb"}}' "$IMAGE" 2>/dev/null)" = "$sum" ]; then
        say "image is current for $(basename "$deb") and the Containerfile"
        return 0
    fi
    w=$root/packaging/wsl
    # One pin for both images: the version and the key come from the WSL build.
    local url fpr ver
    url=$(sed -n 's/^ARG ZABBLY_KEY_URL=//p' "$w/Containerfile")
    fpr=$(sed -n 's/^ARG ZABBLY_KEY_FPR=//p' "$w/Containerfile")
    ver=$(cat "$w/incus-version.txt")
    [ -n "$url" ] && [ -n "$fpr" ] && [ -n "$ver" ] || die "could not read the Incus pin from $w"
    ctx=$(mktemp -d "${TMPDIR:-/tmp}/wei-test-ctx.XXXXXX") || die "mktemp failed"
    cp "$deb" "$ctx/wei.deb"
    if [ -n "$obi" ]; then cp "$obi" "$ctx/wei-obi.deb"; fi
    cp "$here/Containerfile" "$ctx/Containerfile"
    say "building $IMAGE (Incus $ver, $(basename "$deb")${obi:+, $(basename "$obi")})"
    if ! podman build --pull=missing -t "$IMAGE" \
            --label "wei-test.deb=$sum" \
            --build-arg "ZABBLY_KEY_URL=$url" --build-arg "ZABBLY_KEY_FPR=$fpr" --build-arg "INCUS_VERSION=$ver" \
            -f "$ctx/Containerfile" "$ctx" >"$OUT/image-build.log" 2>&1; then
        tail -30 "$OUT/image-build.log" >&2
        rm -rf "${ctx:?}"
        die "image build failed (log: $OUT/image-build.log)"
    fi
    rm -rf "${ctx:?}"
}

# --- The environment ------------------------------------------------------------
boot_env() {
    if exists; then
        say "replacing the earlier $CONTAINER"
        podman rm -f -t 10 "$CONTAINER" >/dev/null || die "could not remove the old $CONTAINER"
    fi
    say "starting $CONTAINER"
    # --privileged and --systemd=always: systemd is PID 1 and incusd runs for
    # real. /var/lib/incus is an anonymous volume (removed with the container),
    # so that Incus's storage is not on the container's overlay filesystem. It is
    # mounted with suid: podman's default is nosuid, and every machine's root
    # file system is under it, so sudo (a setuid program) would not work in any
    # machine, which it does on an ordinary Incus.
    podman run -d --rm --name "$CONTAINER" --privileged --systemd=always --hostname incus-test \
        -v "$VOLUME:/var/cache/incus-test-images" --mount type=volume,destination=/var/lib/incus,suid \
        "$IMAGE" /sbin/init >/dev/null || die "podman run failed"
    local i state=""
    for i in $(seq 1 120); do
        state=$(podman exec "$CONTAINER" systemctl is-system-running 2>/dev/null || true)
        case $state in running|degraded) break ;; esac
        sleep 1
    done
    case $state in running|degraded) ;; *) die "systemd did not come up (state '$state')" ;; esac
    # The units that fail in any rootless container (debugfs, binfmt) are no news;
    # anything else would be.
    local failed
    failed=$(podman exec "$CONTAINER" systemctl list-units --failed --no-legend --plain 2>/dev/null | awk '{print $1}' |
        grep -vE '^(proc-sys-fs-binfmt_misc.automount|sys-kernel-(config|debug|tracing).mount)$' || true)
    [ -z "$failed" ] || say "failed units at boot: $(echo $failed)"
}

install_files() {
    podman exec "$CONTAINER" mkdir -p "$GUEST_DIR" /run/incus-test "$LOG_DIR" || die "exec failed"
    podman cp "$here/guest/." "$CONTAINER:$GUEST_DIR/" || die "copying the scripts failed"
    podman exec "$CONTAINER" sh -c 'chmod +x /opt/incus-test/*; touch /run/incus-test/harness'
    # WEI_AGENT_MUX=on makes the daemon carry its traffic to every
    # machine, Linux too, over one long session (internal/agent/mux) instead of
    # an exec per connection: the whole suite then runs over the session on a
    # real Incus, which is how the Windows path is covered without Windows.
    if [ "${WEI_AGENT_MUX:-}" = on ]; then
        say "the daemon uses the long session for every machine (WEI_AGENT_MUX=on)"
        podman exec "$CONTAINER" sh -c 'mkdir -p /etc/systemd/system/weid.service.d &&
            printf "[Service]\nEnvironment=WEI_AGENT_MUX=on\n" > /etc/systemd/system/weid.service.d/mux.conf &&
            systemctl daemon-reload && systemctl restart weid' || die "could not turn the session on"
    fi
}

if [ $reuse = 1 ]; then
    running || die "no environment is running; start one with test/incus/run.sh"
else
    deb=${DEB:-$(ls -t "$root"/build/e2e/pkg/wei_*_amd64.deb 2>/dev/null | head -n 1)}
    [ -n "$deb" ] && [ -f "$deb" ] || die "no .deb found; run make e2e-pkg (it builds the package)"
    build_image "$deb"
    boot_env
fi
install_files

say "capabilities"
podman exec "$CONTAINER" "$GUEST_DIR/capabilities" | tee "$OUT/capabilities.txt" >&2

if [ $shell = 1 ]; then
    say "shell in $CONTAINER; leave with exit. Stop it with: test/incus/run.sh --down"
    podman exec -it -e INCUS_SOCKET=/var/lib/incus/unix.socket "$CONTAINER" bash
    exit 0
fi

# What is under test.
{
    echo "date: $(date -u +%FT%TZ)"
    echo "package: $(podman exec "$CONTAINER" dpkg-query -W -f='${Package} ${Version}' wei)"
    echo "daemon:  $(podman exec "$CONTAINER" /usr/bin/weid version)"
    echo "daemon sha256: $(podman exec "$CONTAINER" sha256sum /usr/bin/weid | cut -d' ' -f1)"
    echo "incus:   $(podman exec "$CONTAINER" dpkg-query -W -f='${Package} ${Version}' incus)"
    echo "kernel:  $(uname -r)"
} | tee "$OUT/run-info.txt" >&2

say "environment is up: $CONTAINER (started in $((SECONDS - start))s); remove it with test/incus/run.sh --down"
