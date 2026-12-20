#!/bin/bash
# Tests the decision logic of wei-storage against temporary files.
# It needs blkid, mkfs.btrfs, mkfs.ext4 and sfdisk, and runs as root. Loop
# mounts are not attempted: mount, mountpoint and umount are replaced by stubs
# that record what would have been done. The real mount is NOT tested here.
#
#   podman run --rm -v "$PWD/packaging/wsl:/src:ro" docker.io/library/debian:trixie-slim \
#     sh -c 'apt-get update -qq && apt-get install -y -qq btrfs-progs e2fsprogs fdisk >/dev/null && bash /src/test-storage.sh'
# shellcheck disable=SC2034,SC2016 # settings are read by the sourced script; bash -c bodies are single-quoted on purpose
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
script=$here/rootfs/usr/lib/wei/wei-storage
for c in blkid mkfs.btrfs mkfs.ext4 sfdisk truncate; do
    command -v "$c" >/dev/null || { echo "missing command: $c" >&2; exit 2; }
done

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
real_mkfs=$(command -v mkfs.btrfs)

pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   $*"; }
bad() { fail=$((fail + 1)); echo "FAIL $*"; }
check() { # check "name" command...
    local name=$1; shift
    if "$@"; then ok "$name"; else bad "$name"; fi
}

# Stubs, found before the real commands.
stubs=$work/stubs
mkdir -p "$stubs"
cat >"$stubs/mount" <<STUB
#!/bin/sh
echo "mount \$*" >>"$work/calls"
STUB
cat >"$stubs/umount" <<STUB
#!/bin/sh
echo "umount \$*" >>"$work/calls"
STUB
cat >"$stubs/mountpoint" <<STUB
#!/bin/sh
# "mounted" when a marker file named after the directory exists.
for last; do :; done
[ -e "$work/mounted/\$(echo "\$last" | tr / _)" ]
STUB
cat >"$stubs/mkfs.btrfs" <<STUB
#!/bin/sh
echo "mkfs \$*" >>"$work/calls"
if [ -n "\${FAKE_MKFS_HOOK:-}" ]; then sh -c "\$FAKE_MKFS_HOOK"; fi
exec "$real_mkfs" "\$@"
STUB
chmod +x "$stubs"/*
mkdir -p "$work/mounted"
export PATH="$stubs:$PATH"
export WEI_STORAGE_SOURCE_ONLY=1
# shellcheck disable=SC1090
source "$script"
set +e # the script under test sets -e
ensure_btrfs_support() { :; } # the kernel here need not have btrfs

new_case() { # a fresh directory and a clean call log
    case_dir=$work/case.$1
    rm -rf -- "$case_dir" "$work/calls" "$work/mounted"; mkdir -p "$case_dir" "$work/mounted"
    : >"$work/calls"
    STORAGE_SIZE=1G
    STORAGE_DIR=$case_dir/pool
    STORAGE_IMAGE=$STORAGE_DIR/local.btrfs
    STORAGE_MOUNT=$STORAGE_DIR/local
    STORAGE_MOUNT_OPTIONS=noatime
}
calls() { cat "$work/calls"; }
run_start() { ( do_start ) >"$work/out" 2>&1; echo $? >"$work/rc"; rc=$(cat "$work/rc"); }

# --- size parsing
for s in 1G 100G 2T 1024M; do
    check "size $s accepted" size_to_bytes "$s" >/dev/null
done
for s in 512M 0G 10 10K 1.5G -1G "1 G" "" G 9999999T 100g; do
    if size_to_bytes "$s" >/dev/null 2>&1; then bad "size '$s' must be rejected"; else ok "size '$s' rejected (direct)"; fi
done
check "100G is 107374182400 bytes" test "$(size_to_bytes 100G)" = 107374182400

# --- fresh start: creates a sparse btrfs image and mounts it
new_case fresh
run_start
check "fresh: exit 0" test "$rc" = 0
check "fresh: image exists" test -f "$STORAGE_IMAGE"
check "fresh: image mode 600" test "$(stat -c %a "$STORAGE_IMAGE")" = 600
check "fresh: apparent size is 1G" test "$(stat -c %s "$STORAGE_IMAGE")" = 1073741824
used=$(du -k "$STORAGE_IMAGE" | cut -f1)
check "fresh: file is sparse (uses ${used} KiB)" test "$used" -lt 100000
check "fresh: filesystem is btrfs" grep -qx TYPE=btrfs <<<"$(blkid -p -o export "$STORAGE_IMAGE")"
check "fresh: no .partial left" test ! -e "$STORAGE_IMAGE.partial"
check "fresh: mounted once with loop" grep -q "^mount -t btrfs -o loop,noatime -- $STORAGE_IMAGE $STORAGE_MOUNT\$" "$work/calls"
check "fresh: mount dir exists" test -d "$STORAGE_MOUNT"

# --- second start: existing btrfs is mounted and never reformatted
sum=$(sha256sum "$STORAGE_IMAGE" | cut -d' ' -f1)
: >"$work/calls"
run_start
check "rerun: exit 0" test "$rc" = 0
check "rerun: mkfs not called" bash -c '! grep -q "^mkfs" "$0"' "$work/calls"
check "rerun: image unchanged" test "$(sha256sum "$STORAGE_IMAGE" | cut -d' ' -f1)" = "$sum"
check "rerun: mounted" grep -q '^mount ' "$work/calls"

# --- already mounted: nothing at all
touch "$work/mounted/$(echo "$STORAGE_MOUNT" | tr / _)"
: >"$work/calls"
run_start
check "already mounted: exit 0, no calls" test "$rc" = 0 -a ! -s "$work/calls"
# stop only unmounts when mounted
( do_stop ); check "stop: umount called when mounted" grep -q '^umount ' "$work/calls"
rm -f "$work/mounted"/*; : >"$work/calls"
( do_stop ); check "stop: nothing when not mounted" test ! -s "$work/calls"

# --- things that must be refused, byte for byte untouched
refuse_case() { # refuse_case name prepare-function
    new_case "$1"
    mkdir -p "$STORAGE_DIR"
    "$2"
    local before="" after=""
    [[ -f $STORAGE_IMAGE && ! -L $STORAGE_IMAGE ]] && before=$(sha256sum "$STORAGE_IMAGE" | cut -d' ' -f1)
    run_start
    [[ -f $STORAGE_IMAGE && ! -L $STORAGE_IMAGE ]] && after=$(sha256sum "$STORAGE_IMAGE" | cut -d' ' -f1)
    check "$1: refused (exit $rc)" test "$rc" != 0
    check "$1: nothing formatted or mounted" bash -c '! grep -q -e "^mkfs" -e "^mount" "$0"' "$work/calls"
    check "$1: file unchanged" test "$before" = "$after"
    check "$1: no .partial left" test ! -e "$STORAGE_IMAGE.partial"
}
prep_blank() { (umask 077; truncate -s 1G "$STORAGE_IMAGE"); }
prep_ext4() { (umask 077; truncate -s 64M "$STORAGE_IMAGE"); mkfs.ext4 -q -F "$STORAGE_IMAGE"; }
prep_gpt() { (umask 077; truncate -s 64M "$STORAGE_IMAGE"); echo 'label: gpt' | sfdisk -q "$STORAGE_IMAGE"; }
prep_wide() { (umask 077; truncate -s 1G "$STORAGE_IMAGE"); "$real_mkfs" -q "$STORAGE_IMAGE"; chmod 666 "$STORAGE_IMAGE"; }
prep_foreign() { (umask 077; truncate -s 1G "$STORAGE_IMAGE"); "$real_mkfs" -q "$STORAGE_IMAGE"; chown 65534 "$STORAGE_IMAGE"; }
prep_symlink() { (umask 077; truncate -s 1G "$case_dir/other"); "$real_mkfs" -q "$case_dir/other"; ln -s "$case_dir/other" "$STORAGE_IMAGE"; }
prep_dir() { mkdir "$STORAGE_IMAGE"; }
refuse_case blank-file prep_blank
refuse_case ext4-file prep_ext4
refuse_case partition-table prep_gpt
refuse_case world-writable-btrfs prep_wide
refuse_case foreign-owner-btrfs prep_foreign
refuse_case symlink prep_symlink
refuse_case directory prep_dir

# --- non-empty mount point
new_case nonempty
mkdir -p "$STORAGE_MOUNT"; echo data >"$STORAGE_MOUNT/file"
run_start
check "non-empty mount dir: refused" test "$rc" != 0
check "non-empty mount dir: not mounted" bash -c '! grep -q "^mount" "$0"' "$work/calls"
check "non-empty mount dir: file kept" test -f "$STORAGE_MOUNT/file"

# --- bad size: nothing is created
new_case badsize
STORAGE_SIZE=lots
run_start
check "bad size: refused" test "$rc" != 0
check "bad size: nothing created" test ! -e "$STORAGE_DIR"

# --- a leftover temporary file is replaced
new_case stale-partial
mkdir -p "$STORAGE_DIR"; head -c 4096 /dev/urandom >"$STORAGE_IMAGE.partial"
run_start
check "stale .partial: start succeeds" test "$rc" = 0
check "stale .partial: gone, image is btrfs" bash -c 'test ! -e "$1.partial" && blkid -p -o export "$1" | grep -qx TYPE=btrfs' _ "$STORAGE_IMAGE"

# --- interrupted while formatting: no half-made image
new_case interrupted
export FAKE_MKFS_HOOK='sleep 60'
( setsid bash -c 'source "$0"; ensure_btrfs_support() { :; }; STORAGE_SIZE=1G STORAGE_DIR="$1" STORAGE_IMAGE="$1/local.btrfs" STORAGE_MOUNT="$1/local"; do_start' "$script" "$STORAGE_DIR" >"$work/out" 2>&1 & echo $! >"$work/pid" )
for _ in $(seq 50); do grep -q '^mkfs' "$work/calls" 2>/dev/null && break; sleep 0.1; done
pid=$(cat "$work/pid")
check "interrupted: temporary file existed during mkfs" test -e "$STORAGE_IMAGE.partial"
kill -TERM -- "-$pid" 2>/dev/null
for _ in $(seq 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
unset FAKE_MKFS_HOOK
check "interrupted: script exited" bash -c '! kill -0 "$0" 2>/dev/null' "$pid"
check "interrupted: no .partial left" test ! -e "$STORAGE_IMAGE.partial"
check "interrupted: no image under the real name" test ! -e "$STORAGE_IMAGE"
check "interrupted: nothing mounted" bash -c '! grep -q "^mount" "$0"' "$work/calls"
run_start
check "interrupted: next start succeeds" test "$rc" = 0

# --- the real name appears while we format: it is left alone
new_case race
export FAKE_MKFS_HOOK="echo precious > '$STORAGE_IMAGE'"
run_start
unset FAKE_MKFS_HOOK
check "race: refused" test "$rc" != 0
check "race: other file untouched" test "$(cat "$STORAGE_IMAGE")" = precious
check "race: no .partial left" test ! -e "$STORAGE_IMAGE.partial"

echo
echo "passed: $pass, failed: $fail"
[[ $fail == 0 ]]
