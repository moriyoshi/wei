#!/bin/bash
# First-run setup for the wei WSL distribution: it creates the
# account (UID 10000, see below) and makes it the default user.
#
# Two ways to use it:
#
#   Interactive (no options). WSL runs it as root the first time you open a
#   shell (see /etc/wsl-distribution.conf). It asks for a user name and a
#   password. Safe to run again, for example after a failure.
#
#   Unattended (--user, from a script). Never asks anything. See --help.
#
# "The setup is complete" is decided from the system itself, not from a flag
# file: the account exists, is in its groups, is WSL's default user in
# /etc/wsl.conf, and can use sudo (a password is set, or this script gave it
# passwordless sudo). A run without options then asks nothing and exits 0.
#
# Why UID 10000 and not 1000: all WSL 2 distributions share one cgroup tree, and
# systemd names the user's cgroups after the UID (user-UID.slice/user@UID.service).
# Almost every other distribution gives its first user UID 1000, so an account
# with UID 1000 here shares those cgroups with it. When the last session of our
# user ends, systemd tries to stop user@1000.service, finds the other
# distribution's processes in it (it sees them as PID 0 and cannot signal them),
# and waits for the two-minute timeout; logins in that time print "Failed to
# start the systemd user session". This number must be the same as oobe.defaultUid
# in /etc/wsl-distribution.conf (verify-tar.py checks that).
#
# Accounts made by the first versions of the image have UID 1000 (LEGACY_UID).
# They count as the setup account here, and are left as they are.
set -uo pipefail

readonly UID_WANTED=10000
readonly LEGACY_UID=1000
readonly GROUPS_WANTED=(sudo incus-admin)
readonly WSL_CONF=${WSL_CONF:-/etc/wsl.conf}
readonly SUDOERS_DIR=${SUDOERS_DIR:-/etc/sudoers.d}
readonly SELF=${0##*/}
# Debian's own rule for user names, which also keeps them safe in files and
# commands: lower case letters, digits, "_" and "-", starting with a letter or
# "_", up to 32 characters.
readonly NAME_RE='^[a-z_][a-z0-9_-]{0,31}$'
# The form of a crypt(3) hash: a scheme ($5$ sha256, $6$ sha512, $y$ and $gy$
# yescrypt, $2a$ $2b$ $2y$ bcrypt, $1$ md5), then only characters that cannot
# break the "user:hash" line given to chpasswd (no colon, space or newline).
# shellcheck disable=SC2016 # a regular expression: the $ signs are literal
readonly HASH_RE='^\$(1|5|6|y|gy|2a|2b|2y)\$[A-Za-z0-9./$=,-]{16,500}$'

SUDOERS_CAND=""   # candidate sudoers file, checked in /run (not in /etc/sudoers.d)
SUDOERS_TMP=""    # its copy beside the final place, while being moved in
DEFAULT_CHANGED=no
cleanup() { rm -f -- "$SUDOERS_CAND" "$SUDOERS_TMP"; }
trap cleanup EXIT

die() { echo "oobe: $*" >&2; exit 1; }
usage_error() { echo "oobe: $*" >&2; echo "Try '$SELF --help'." >&2; exit 2; }

usage() {
    cat <<EOF
Usage: $SELF                      ask for a user name and a password
       $SELF --user NAME --no-password
       $SELF --user NAME --password-hash-stdin
       $SELF --help

Creates the account NAME with UID $UID_WANTED, in the groups ${GROUPS_WANTED[*]}, and
makes it the default user of this WSL distribution. Run as root.

With --user nothing is ever asked, and exactly one password option is needed:

  --no-password          leave the password locked, and let NAME use sudo
                         without a password (a file in $SUDOERS_DIR,
                         checked with visudo before it is put in place)
  --password-hash-stdin  read one crypt(3) hash from standard input (for
                         example from "openssl passwd -6") and set it as the
                         password. A plain password is never accepted, and a
                         hash is never accepted as an argument or from the
                         environment.

Members of the incus-admin group are root-equivalent through Incus anyway,
which is why passwordless sudo adds little risk in this image.

Running it again with the same options changes nothing. A different name is
refused while that account exists (also when an older image gave it UID
$LEGACY_UID: such an account is accepted as it is). Without options, a finished
setup is only confirmed. Exit status: 0 done, 1 failed, 2 wrong usage.

The UID is $UID_WANTED, not 1000, because all WSL 2 distributions share one cgroup tree
and most of them give their first user UID 1000.

From Windows (in PowerShell, or as wsl.exe from a Linux shell):

  wsl.exe -d NAME --cd / -u root -e /usr/lib/wei/oobe.sh --user alice --no-password
  wsl.exe --terminate NAME

--terminate makes WSL read the new default user. --cd / stops wsl.exe from
trying to carry the current Windows folder into the distribution, which prints
"Failed to translate" (harmless) when that folder is another distribution's.
EOF
}

# --- the pieces ------------------------------------------------------------

valid_name() { [[ $1 =~ $NAME_RE ]] && [[ $1 != root ]]; }

in_group() { id -nG -- "$1" 2>/dev/null | tr ' ' '\n' | grep -qx -- "$2"; }

# Put every wanted group in place, skipping any that do not exist.
ensure_groups() {
    local user=$1 g
    for g in "${GROUPS_WANTED[@]}"; do
        if getent group "$g" >/dev/null; then
            in_group "$user" "$g" || usermod -aG "$g" "$user" || die "could not add $user to $g"
        else
            echo "oobe: warning: group $g does not exist" >&2
        fi
    done
}

groups_complete() {
    local user=$1 g
    for g in "${GROUPS_WANTED[@]}"; do
        getent group "$g" >/dev/null || continue
        in_group "$user" "$g" || return 1
    done
}

# find_account: sets ACCOUNT_NAME and ACCOUNT_UID to the account this script
# manages: the owner of UID_WANTED, else the owner of LEGACY_UID (made by an
# older image). Returns 1, with both empty, when there is none.
ACCOUNT_NAME=""
ACCOUNT_UID=""
find_account() {
    local u n
    ACCOUNT_NAME="" ACCOUNT_UID=""
    for u in "$UID_WANTED" "$LEGACY_UID"; do
        n=$(getent passwd "$u" | cut -d: -f1)
        if [[ -n $n ]]; then ACCOUNT_NAME=$n ACCOUNT_UID=$u; return 0; fi
    done
    return 1
}

ask_name() {
    local name
    echo "Create your user account. It does not need to match your Windows user name."
    while true; do
        if ! read -r -p 'Enter new UNIX username: ' name; then
            echo >&2
            die "no input; run /usr/lib/wei/oobe.sh again from a terminal"
        fi
        if ! valid_name "$name"; then
            echo "Use 1 to 32 lower case letters, digits, '_' or '-', starting with a letter or '_'." >&2
        elif getent passwd "$name" >/dev/null; then
            echo "The name '$name' is already taken." >&2
        else
            REPLY_NAME=$name
            return 0
        fi
    done
}

create_user() {
    local name=$1
    # useradd makes the account all at once, but may stop before the home
    # directory is complete; running this script again finishes that.
    useradd --uid "$UID_WANTED" --create-home --shell /bin/bash --comment '' -- "$name" ||
        die "could not create the user '$name'"
}

# password_state USER: P (usable password), L (locked) or NP (empty).
password_state() { passwd -S "$1" 2>/dev/null | awk '{print $2}'; }
password_is_set() { [[ $(password_state "$1") == P ]]; }

ask_password() {
    local user=$1
    for _ in 1 2 3; do
        echo "Set a password for $user (needed for sudo)."
        if passwd "$user" && password_is_set "$user"; then
            return 0
        fi
        echo "The password was not set." >&2
    done
    return 1
}

# --- passwordless sudo -------------------------------------------------------

sudoers_file() { echo "$SUDOERS_DIR/90-wei-$1"; }
sudoers_text() {
    printf '# Written by %s: %s may use sudo without a password.\n' "$SELF" "$1"
    printf '# Members of incus-admin are root-equivalent through Incus anyway.\n'
    printf '%s ALL=(ALL:ALL) NOPASSWD: ALL\n' "$1"
}
# True when the file exists and is exactly what this script writes.
has_passwordless_sudo() {
    local f
    f=$(sudoers_file "$1")
    [[ -f $f && ! -L $f ]] && [[ $(cat -- "$f") == "$(sudoers_text "$1")" ]]
}

# prepare_sudoers NAME: writes the candidate in /run, away from the sudoers
# folder, and has visudo check it, so a rejected or unneeded file never touches
# /etc/sudoers.d.
prepare_sudoers() {
    local name=$1
    SUDOERS_CAND=$(mktemp /run/wei-sudoers.XXXXXX) || die "cannot write in /run"
    sudoers_text "$name" >"$SUDOERS_CAND" || die "cannot write $SUDOERS_CAND"
    chmod 0440 "$SUDOERS_CAND"
    visudo -c -q -f "$SUDOERS_CAND" >/dev/null 2>&1 || die "visudo rejected the sudoers file for '$name'; nothing was changed"
}

# install_sudoers NAME: copy beside the final name (a name sudo ignores), then
# rename, so sudo never sees a half-written file.
install_sudoers() {
    local name=$1 final
    final=$(sudoers_file "$name")
    if has_passwordless_sudo "$name" && [[ $(stat -c %a "$final") == 440 ]]; then
        return 0
    fi
    SUDOERS_TMP=$(mktemp "$SUDOERS_DIR/.wei.XXXXXX") || die "cannot write in $SUDOERS_DIR"
    if ! { cat -- "$SUDOERS_CAND" >"$SUDOERS_TMP" && chmod 0440 "$SUDOERS_TMP"; }; then
        die "cannot write $SUDOERS_TMP"
    fi
    mv -f -- "$SUDOERS_TMP" "$final" || die "cannot install $final"
    SUDOERS_TMP=""
}

remove_sudoers() {
    local f
    f=$(sudoers_file "$1")
    if [[ -e $f || -L $f ]]; then
        rm -f -- "$f" && echo "Removed passwordless sudo for $1."
    fi
}

# --- password from a hash -----------------------------------------------------

# read_hash: one line from standard input, with a trailing CR/LF removed, into
# HASH. Nothing here prints the value.
read_hash() {
    local line="" extra=""
    IFS= read -r line || [[ -n $line ]] || usage_error "--password-hash-stdin: standard input is empty"
    if IFS= read -r extra || [[ -n $extra ]]; then
        extra=${extra%$'\r'}
        [[ -z $extra ]] || usage_error "--password-hash-stdin: more than one line on standard input"
    fi
    line=${line%$'\r'}
    [[ $line =~ $HASH_RE ]] || usage_error "--password-hash-stdin: standard input is not a crypt(3) hash (expected \$6\$..., \$y\$..., and so on)"
    HASH=$line
}

current_hash() { getent shadow "$1" | cut -d: -f2; }

set_hash() {
    local name=$1
    if [[ $(current_hash "$name") == "$HASH" ]]; then
        return 0
    fi
    # The hash goes in through a pipe, never through an argument.
    printf '%s:%s\n' "$name" "$HASH" | chpasswd -e || die "chpasswd failed for '$name'"
}

# --- WSL's default user ------------------------------------------------------------

wsl_default_user() {
    [[ -f $WSL_CONF ]] || return 0
    awk '
        /^[[:space:]]*\[/ { insec = ($0 ~ /^[[:space:]]*\[user\][[:space:]]*$/); next }
        insec && /^[[:space:]]*default[[:space:]]*=/ { sub(/^[^=]*=[[:space:]]*/, ""); sub(/[[:space:]]*$/, ""); print; exit }
    ' "$WSL_CONF"
}

# set_default_user NAME: [user] default=NAME in wsl.conf, keeping the rest.
# Does nothing when it is already so.
set_default_user() {
    local name=$1 tmp
    [[ $(wsl_default_user) == "$name" ]] && return 0
    DEFAULT_CHANGED=yes
    tmp=$(mktemp "${WSL_CONF}.XXXXXX") || die "cannot write $WSL_CONF"
    if [[ -f $WSL_CONF ]]; then
        awk -v user="$name" '
            /^[[:space:]]*\[/ { if (insec && !done) { print "default=" user; done = 1 } insec = ($0 ~ /^[[:space:]]*\[user\][[:space:]]*$/); seen = seen || insec; print; next }
            insec && /^[[:space:]]*default[[:space:]]*=/ { if (!done) { print "default=" user; done = 1 } next }
            { print }
            END { if (insec && !done) print "default=" user
                  if (!seen) { print ""; print "[user]"; print "default=" user } }
        ' "$WSL_CONF" >"$tmp"
    else
        printf '[user]\ndefault=%s\n' "$name" >"$tmp"
    fi
    if ! { chmod 0644 "$tmp" && mv -f -- "$tmp" "$WSL_CONF"; }; then
        rm -f -- "$tmp"
        die "cannot update $WSL_CONF"
    fi
}

# --- is the setup finished? ------------------------------------------------------------

# setup_complete NAME: the account is the one WSL opens, is in its groups, and
# can use sudo.
setup_complete() {
    local name=$1
    [[ $(wsl_default_user) == "$name" ]] || return 1
    groups_complete "$name" || return 1
    password_is_set "$name" || has_passwordless_sudo "$name"
}

next_steps() {
    local name=$1
    cat <<MSG

Your account '$name' is ready, in the sudo and incus-admin groups.

Next steps:
  wei init    write a Vagrantfile in the current folder
  wei up      create, start and provision its machines
  weid ui     open the web UI in your Windows browser (one-time login)
  incus list              see the machines in Incus
  Docs: /usr/share/doc/wei/ (install-wsl.md explains idle shutdown
  and the shared WSL network)

MSG
}

# --- the two modes --------------------------------------------------------------------------

interactive() {
    local name
    if find_account; then
        name=$ACCOUNT_NAME
        if setup_complete "$name"; then
            echo "wei: the account '$name' is set up. Nothing to do."
            echo "  wei init    write a Vagrantfile; then wei up"
            echo "  weid ui     open the web UI in your Windows browser"
            return 0
        fi
        echo "The account '$name' (UID $ACCOUNT_UID) already exists; checking its setup."
    else
        ask_name
        name=$REPLY_NAME
        create_user "$name"
    fi
    ensure_groups "$name"
    if ! password_is_set "$name" && ! has_passwordless_sudo "$name"; then
        ask_password "$name" || die "no password was set for '$name'. Run /usr/lib/wei/oobe.sh again."
    fi
    set_default_user "$name"
    next_steps "$name"
}

unattended() {
    local name=$1 mode=$2 owner="" existing_uid
    # Everything that can be checked without changing anything comes first.
    if find_account; then owner=$ACCOUNT_NAME; fi
    if [[ -n $owner && $owner != "$name" ]]; then
        die "the account with UID $ACCOUNT_UID is '$owner', so '$name' cannot be created. Use --user $owner, or remove that account first."
    fi
    if [[ -z $owner ]] && existing_uid=$(getent passwd "$name" | cut -d: -f3) && [[ -n $existing_uid ]]; then
        die "the name '$name' is already used by UID $existing_uid; choose another name."
    fi
    local tool
    for tool in useradd usermod; do command -v "$tool" >/dev/null || die "$tool not found"; done
    case $mode in
        no-password)
            for tool in visudo passwd; do command -v "$tool" >/dev/null || die "$tool not found"; done
            prepare_sudoers "$name"
            ;;
        hash)
            command -v chpasswd >/dev/null || die "chpasswd not found"
            ;;
    esac

    local created=no
    if [[ -z $owner ]]; then
        create_user "$name"
        created=yes
    fi
    ensure_groups "$name"
    case $mode in
        no-password)
            [[ $(password_state "$name") == L ]] || passwd -l "$name" >/dev/null || die "cannot lock the password of '$name'"
            install_sudoers "$name"
            ;;
        hash)
            set_hash "$name"
            remove_sudoers "$name"
            ;;
    esac
    set_default_user "$name"
    if [[ $created == yes ]]; then
        echo "Created '$name' (UID $UID_WANTED) in ${GROUPS_WANTED[*]}."
    else
        echo "The account '$name' is set up."
    fi
    if [[ $DEFAULT_CHANGED == yes ]]; then
        echo "'$name' is now this distribution's default user. WSL reads that when the distribution"
        echo "starts, so run 'wsl.exe --terminate <distribution name>' once from Windows."
    fi
}

main() {
    local name="" mode="" have_user=no
    while (($# > 0)); do
        case $1 in
            -h | --help) usage; exit 0 ;;
            --user)
                (($# >= 2)) || usage_error "--user needs a name"
                [[ $have_user == no ]] || usage_error "--user given twice"
                name=$2; have_user=yes; shift 2 ;;
            --user=*)
                [[ $have_user == no ]] || usage_error "--user given twice"
                name=${1#--user=}; have_user=yes; shift ;;
            --no-password | --password-hash-stdin)
                [[ -z $mode ]] || usage_error "give exactly one of --no-password and --password-hash-stdin"
                mode=${1#--}; shift ;;
            -*) usage_error "unknown option '$1'" ;;
            *) usage_error "unexpected argument '$1'" ;;
        esac
    done

    if [[ $have_user == no ]]; then
        [[ -z $mode ]] || usage_error "--$mode needs --user NAME"
    else
        [[ -n $mode ]] || usage_error "--user needs exactly one of --no-password and --password-hash-stdin"
        valid_name "$name" || usage_error "'$name' is not a valid user name: use 1 to 32 lower case letters, digits, '_' or '-', starting with a letter or '_' (not 'root')"
        if [[ $mode == password-hash-stdin ]]; then read_hash; mode="hash"; fi
    fi

    [[ $EUID -eq 0 ]] || die "run this as root"

    # One run at a time: WSL may start this script while a script is using it.
    if command -v flock >/dev/null && exec 9>/run/wei-oobe.lock; then
        flock -w 60 9 || die "another run of this script is still working"
    fi

    if [[ $have_user == yes ]]; then
        unattended "$name" "$mode"
    else
        interactive
    fi
}

main "$@"
