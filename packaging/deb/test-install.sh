#!/bin/sh
# Installs, upgrades, removes and purges the package in a throwaway Debian
# container, and checks what it puts on the system and what it leaves behind: the
# command with no Ruby on the computer, the packaged daemon and its web UI with the
# screen viewer, the completion files, the state directory (with the MCP tokens)
# across an upgrade, remove and purge.
#
# Usage: packaging/deb/test-install.sh OLD.deb NEW.deb [WEI-OBI.deb]
#   OLD is an older build of the package (any version lower than NEW, for example
#   the one in use), NEW the one under test. Use copies in a folder of your own, not
#   the files you ship. WEI-OBI.deb, the optional package of OBI built with NEW, is installed, removed and purged on top of it. For machines that keep running across an upgrade (real
#   Incus, systemd) see test-upgrade-env.sh.
#
# Needs podman and a network (apt installs curl, openssh-client, ruby, zsh and a
# stand-in for the Incus package). The container is named
# wei-test-deb-PID and goes away when the script ends. There is no
# systemd in it, so the unit is not started.
set -eu

[ $# -eq 2 ] || [ $# -eq 3 ] || { echo "usage: $0 OLD.deb NEW.deb [WEI-OBI.deb]" >&2; exit 2; }
old=$(readlink -f -- "$1")
new=$(readlink -f -- "$2")
obi=
if [ $# -eq 3 ]; then obi=$(readlink -f -- "$3"); fi
if [ ! -f "$old" ] || [ ! -f "$new" ] || { [ -n "$obi" ] && [ ! -f "$obi" ]; }; then echo "test-install.sh: a .deb is missing" >&2; exit 2; fi
command -v podman >/dev/null 2>&1 || { echo "test-install.sh: podman is required" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)

name=wei-test-deb-$$
exec podman run --rm -i --name "$name" \
    -v "$old:/test/old.deb:ro" -v "$new:/test/new.deb:ro" ${obi:+-v "$obi:/test/obi.deb:ro"} \
    -v "$here/../verify-binaries.sh:/test/verify-binaries.sh:ro" \
    "${BASE_IMAGE:-docker.io/library/debian:trixie-slim}" bash -s <<'INNER'
failures=0
n=0
check() { # check "what" command...
    desc=$1; shift
    n=$((n + 1))
    if "$@" >/tmp/check.out 2>&1; then
        echo "ok   $desc"
    else
        echo "FAIL $desc"
        sed 's/^/       /' /tmp/check.out | head -20
        failures=$((failures + 1))
    fi
}
absent() { [ ! -e "$1" ] && [ ! -L "$1" ]; }
export DEBIAN_FRONTEND=noninteractive
apt() { apt-get -q -y "$@" >/tmp/apt.out 2>&1 || { cat /tmp/apt.out; return 1; }; }

oldver=$(dpkg-deb -f /test/old.deb Version)
newver=$(dpkg-deb -f /test/new.deb Version)
check "the packages have different versions ($oldver, $newver), the new one the higher" \
    sh -c 'dpkg --compare-versions "$0" lt "$1"' "$oldver" "$newver"

# --- the control data of the new package -------------------------------------------------
check "Depends names neither ruby nor ssh" sh -c '! dpkg-deb -f /test/new.deb Depends | grep -Eq "ruby|ssh"'
check "Recommends has openssh-client and not ruby" sh -c 'r=$(dpkg-deb -f /test/new.deb Recommends); echo "$r"; echo "$r" | grep -q openssh-client && ! echo "$r" | grep -q ruby'
check "Suggests has ansible and ruby (>= 1:2.7)" sh -c 's=$(dpkg-deb -f /test/new.deb Suggests); echo "$s"; echo "$s" | grep -q ansible && echo "$s" | grep -q "ruby (>= 1:2.7)"'
check "no file in the package is named vagrant" sh -c '! dpkg-deb --fsys-tarfile /test/new.deb | tar -t | grep -E "(^|/)vagrant$"'
check "the maintainer scripts never run incus (machines belong to Incus)" sh -c '
    d=$(mktemp -d); dpkg-deb -e /test/new.deb "$d"
    ! grep -Ev "^[[:space:]]*#" "$d"/postinst "$d"/prerm "$d"/postrm | grep -E "(^|[;&|(\`]|[[:space:]])incus([[:space:]]|$)"'
check "the package ships the files at the paths we expect" sh -c '
    dpkg-deb --fsys-tarfile /test/new.deb | tar -t | sed "s|^\./||" | sort >/tmp/files
    for f in usr/bin/wei usr/bin/weid \
        usr/share/bash-completion/completions/wei \
        usr/share/zsh/vendor-completions/_wei \
        usr/share/doc/wei/cli.md usr/share/doc/wei/screens.md \
        usr/share/doc/wei/mcp.md usr/share/doc/wei/THIRD_PARTY_NOTICES.txt \
        etc/wei/config.yaml; do
        grep -qx "$f" /tmp/files || { echo "missing $f"; exit 1; }
    done'

# --- a stand-in for the Incus package, which the real one depends on, and tools -----------
mkdir -p /tmp/fake-incus/DEBIAN
cat >/tmp/fake-incus/DEBIAN/control <<CTL
Package: incus
Version: 99:0
Architecture: all
Maintainer: test <test@localhost.invalid>
Description: stand-in for the Incus package
CTL
dpkg-deb --build /tmp/fake-incus /tmp/fake-incus.deb >/dev/null
# The base image keeps docs and lintian overrides out of packages. Ours go in,
# as in the WSL image, so that they can be checked.
printf 'path-include=/usr/share/doc/wei/*\npath-include=/usr/share/lintian/overrides/wei\npath-include=/usr/share/man/man1/wei.1.gz\npath-include=/usr/share/man/man8/weid.8.gz\n' \
    >/etc/dpkg/dpkg.cfg.d/zz-wei-test
apt update
apt install /tmp/fake-incus.deb curl

vf=/tmp/vf
mkdir -p "$vf"
cat >"$vf/Vagrantfile" <<'VF'
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13"
  config.vm.hostname = "web"
  config.vm.provision "shell", inline: "echo hi"
end
VF

# --- part 1: the new package alone, without Recommends -------------------------------------
echo "--- install $newver without recommends"
apt install --no-install-recommends /test/new.deb
check "installed at $newver" sh -c '[ "$(dpkg-query -W -f "\${Version}" wei)" = "'"$newver"'" ]'
check "/usr/bin/wei is an executable file" sh -c '[ -f /usr/bin/wei ] && [ -x /usr/bin/wei ]'
check "there is no ruby on this machine" absent /usr/bin/ruby
check "the incus-admin group exists" getent group incus-admin
check "no vagrant command" sh -c '! command -v vagrant'
check "the command's own Ruby reads a Vagrantfile (validate), with no Ruby installed" sh -c 'cd /tmp/vf && wei validate'
check "a Vagrantfile that raises is reported with its line, exit status 1" sh -c '
    mkdir -p /tmp/bad && cd /tmp/bad && printf "\nraise \"boom\"\n" >Vagrantfile
    out=$(wei validate 2>&1); rc=$?; echo "$out"
    [ $rc -ne 0 ] && echo "$out" | grep -q "boom" && echo "$out" | grep -q "Vagrantfile:2"'
check "wei mcp --help works" sh -c 'wei mcp --help | grep -q "Model Context Protocol"'
# The packaged daemon and command, run: the web UI with the screen viewer, its policy, no fake engine.
check "the packaged programs pass verify-binaries.sh" bash /test/verify-binaries.sh /usr/bin/weid /usr/bin/wei
check "wei holds nothing of OBI: no program, no helper, no unit, no user wei-obi, no notices folder" sh -c '
    [ ! -e /usr/libexec/wei/obi ] && [ ! -e /usr/libexec/wei/wei-obi ] && [ ! -e /usr/lib/systemd/system/wei-obi.service ] &&
    [ ! -e /usr/share/doc/wei/obi ] && ! getent passwd wei-obi'
if [ -f /test/obi.deb ]; then
    echo "--- the optional package wei-obi on top of $newver"
    check "wei-obi has the version of wei and depends on exactly it" sh -c '
        [ "$(dpkg-deb -f /test/obi.deb Version)" = "'"$newver"'" ] && dpkg-deb -f /test/obi.deb Depends | grep -qF "wei (= '"$newver"')"'
    apt install /test/obi.deb
    check "OBI and its helper are installed (0755, root), with the unit, the release's notices and the user the unit runs as" sh -c '
        for f in /usr/libexec/wei/obi /usr/libexec/wei/wei-obi; do
            [ -f "$f" ] && [ ! -L "$f" ] && [ "$(stat -c %a "$f")" = 755 ] && [ "$(stat -c %u:%g "$f")" = 0:0 ] || { echo "$f"; exit 1; }
        done
        [ -s /usr/lib/systemd/system/wei-obi.service ] && [ -s /usr/lib/sysusers.d/wei-obi.conf ] && [ -s /usr/share/doc/wei-obi/obi/LICENSE ] &&
        [ -s /usr/share/doc/wei-obi/obi/NOTICE ] && [ -d /usr/share/doc/wei-obi/obi/NOTICES ] && [ -s /usr/share/doc/wei-obi/copyright ]
        getent passwd wei-obi | grep -q "/usr/sbin/nologin$"'
    check "the program of OBI is the file of the package: dpkg -V finds no change in it, and the helper's tools (nsenter, unshare, setpriv) are on the PATH" sh -c '
        out=$(dpkg -V wei-obi); echo "$out"; ! echo "$out" | grep -q "libexec/wei/obi"
        command -v nsenter && command -v unshare && command -v setpriv'
    check "the helper runs and names itself" sh -c '/usr/libexec/wei/wei-obi --version | grep -q "^wei-obi "'
    check "installing wei-obi changed nothing of wei (dpkg -V wei is clean apart from files the earlier steps changed)" sh -c '! dpkg -V wei | grep -q "obi"'
    apt remove wei-obi
    check "removing wei-obi takes its program, helper, unit and notices away and leaves wei installed, with the user wei-obi in place" sh -c '
        [ ! -e /usr/libexec/wei/obi ] && [ ! -e /usr/libexec/wei/wei-obi ] && [ ! -e /usr/lib/systemd/system/wei-obi.service ] && [ ! -e /usr/share/doc/wei-obi ] &&
        dpkg -s wei >/dev/null 2>&1 && [ -x /usr/bin/weid ] && getent passwd wei-obi'
    apt install /test/obi.deb
    apt purge wei-obi
    check "purging wei-obi leaves the system user (a package never removes one) and nothing else of it" sh -c '
        [ ! -e /usr/libexec/wei/obi ] && [ ! -e /usr/share/doc/wei-obi ] && ! dpkg -s wei-obi >/dev/null 2>&1 && getent passwd wei-obi && [ -x /usr/bin/weid ]'
    apt install /test/obi.deb
    check "removing wei removes wei-obi with it (it depends on wei)" sh -c 'apt-get -q -y remove wei >/dev/null 2>&1; ! dpkg -s wei-obi 2>/dev/null | grep -q "^Status: install ok installed"'
fi
apt remove wei
apt purge wei

# --- part 2: an upgrade over the older package, with state ---------------------------------
echo "--- install $oldver, then upgrade to $newver"
apt install /test/old.deb
dpkg -L wei | sort >/tmp/old-owned
state=/var/lib/wei
mkdir -p $state/specs/keep $state/uploads
echo '{"keep":"this"}' >$state/specs/keep/spec.json
printf '{"tokens":[{"id":"t1","hash":"x"}]}\n' >$state/mcp-tokens.json
chmod 600 $state/mcp-tokens.json
echo "# edited" >>/etc/wei/config.yaml
sums=$(cd $state && find . -type f | sort | xargs sha256sum)
echo "$sums" >/tmp/state-sums
apt install /test/new.deb
dpkg -L wei | sort >/tmp/new-owned
check "upgraded to $newver" sh -c '[ "$(dpkg-query -W -f "\${Version}" wei)" = "'"$newver"'" ]'
check "the state directory is untouched by the upgrade (specs, uploads, tokens)" sh -c 'cd /var/lib/wei && find . -type f | sort | xargs sha256sum | diff - /tmp/state-sums && [ "$(stat -c %a mcp-tokens.json)" = 600 ]'
check "the edited configuration survived the upgrade" grep -q "^# edited$" /etc/wei/config.yaml
check "dpkg -V reports only the edited configuration" sh -c 'out=$(dpkg -V wei); echo "$out"; ! echo "$out" | grep -v "config.yaml" | grep -q .'
check "nothing that only the old package owned is left over" sh -c '
    left=; for f in $(comm -23 /tmp/old-owned /tmp/new-owned); do [ -f "$f" ] || [ -L "$f" ] && left="$left $f"; done; echo "left:$left"; [ -z "$left" ]'
check "the manual pages are installed (wei(1), weid(8)) and are gzip files of roff" sh -c '
    for f in /usr/share/man/man1/wei.1.gz /usr/share/man/man8/weid.8.gz; do
        [ -f "$f" ] && zcat "$f" | head -n 3 | grep -q "^\.TH " || { echo "$f"; exit 1; }
    done'
check "the command reads the Vagrantfile after the upgrade (validate)" sh -c 'cd /tmp/vf && wei validate'
check "modes: the command and the daemon are 0755, completions 0644" sh -c '
    [ "$(stat -c %a /usr/bin/wei /usr/bin/weid | tr "\n" " ")" = "755 755 " ] &&
    [ "$(stat -c %a /usr/share/bash-completion/completions/wei /usr/share/zsh/vendor-completions/_wei | tr "\n" " ")" = "644 644 " ]'
check "the zsh completion file starts with #compdef" sh -c '[ "$(head -n1 /usr/share/zsh/vendor-completions/_wei)" = "#compdef wei" ]'
check "the bash completion file loads and completes commands" bash -c '
    . /usr/share/bash-completion/completions/wei
    complete -p wei | grep -q _wei
    COMP_WORDS=(wei up); COMP_CWORD=1; _wei
    printf "%s\n" "${COMPREPLY[@]}" | grep -qx up'
# A pty session of zsh, to find out whether the file really completes.
cat >/tmp/zsh-test.zsh <<'ZS'
zmodload zsh/zpty
zpty z 'zsh -f -i'
zpty -w z 'PS1="> "; autoload -U compinit; compinit -u -d /tmp/zd; setopt nolistambiguous'
sleep 2
zpty -r -t z junk; zpty -r -t z junk; zpty -r -t z junk
zpty -w -n z $'wei snap\t'
sleep 1
zpty -r -t z out
print -r -- "$out"
[[ $out == *"wei snapshot"* ]]
ZS
check "the zsh completion file completes on the first Tab (a pty session)" sh -c \
    'apt-get -q -y install zsh >/dev/null 2>&1 && zsh -f /tmp/zsh-test.zsh'
check "the packaged programs pass verify-binaries.sh after the upgrade" bash /test/verify-binaries.sh /usr/bin/weid /usr/bin/wei

echo "--- remove"
apt remove wei
check "the command is gone" absent /usr/bin/wei
check "the daemon is gone" absent /usr/bin/weid
check "the bash completion is gone" absent /usr/share/bash-completion/completions/wei
check "the zsh completion is gone" absent /usr/share/zsh/vendor-completions/_wei
check "the docs are gone" absent /usr/share/doc/wei
check "the configuration is kept after remove" test -f /etc/wei/config.yaml
check "the state is kept after remove (specs, uploads, MCP tokens)" sh -c 'cd /var/lib/wei && find . -type f | sort | xargs sha256sum | diff - /tmp/state-sums'
check "ruby and ssh stay installed (they were not ours to remove)" sh -c 'command -v ruby && command -v ssh'
check "no file of the package is left (apart from the configuration)" sh -c '
    left=; for f in $(grep -v "^/etc/wei" /tmp/new-owned); do
        [ -f "$f" ] || [ -L "$f" ] && left="$left $f"; done; echo "left:$left"; [ -z "$left" ]'

echo "--- purge"
apt purge wei
check "the configuration is gone after purge" absent /etc/wei
check "the state folder is gone after purge, with the MCP tokens" sh -c '[ ! -e /var/lib/wei ] && [ ! -e /var/lib/wei/mcp-tokens.json ]'
check "dpkg has forgotten the package" sh -c '! dpkg -s wei >/dev/null 2>&1'
check "the incus-admin group is not removed" getent group incus-admin
if [ -f /test/obi.deb ]; then
    check "after the purge of wei the package wei-obi is no longer installed and the files of OBI are gone, and the system user wei-obi stays (a package never removes one)" sh -c '
        [ ! -e /usr/libexec/wei ] && [ ! -e /usr/lib/systemd/system/wei-obi.service ] && [ ! -e /usr/share/doc/wei-obi ] && ! dpkg -s wei-obi 2>/dev/null | grep -q "^Status: install ok installed" && getent passwd wei-obi'
fi

echo
if [ "$failures" -ne 0 ]; then
    echo "test-install.sh: $failures of $n checks failed"
    exit 1
fi
echo "test-install.sh: all $n checks passed"
INNER
