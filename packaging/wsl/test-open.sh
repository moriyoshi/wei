#!/bin/bash
# Tests rootfs/usr/lib/wei/open (the BROWSER, xdg-open and
# explorer.exe shims) in throwaway podman containers, with fake wslpath,
# rundll32.exe and explorer.exe that record their arguments byte for byte.
#
#   packaging/wsl/test-open.sh
#
# No Windows, no WSL, no wsl.exe. It cannot show what real Windows does with the
# arguments: see docs/install-wsl.md, "Opening Windows programs".
# shellcheck disable=SC2016 # bash -c bodies are single-quoted on purpose
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
image=localhost/wei-test-open:1
prefix=wei-test-open
base=${BASE_IMAGE:-docker.io/library/debian:trixie}
work=$(mktemp -d)
cleanup() {
    podman ps -a --format '{{.Names}}' | grep "^$prefix" | xargs -r podman rm -f >/dev/null 2>&1
    [[ ${KEEP_IMAGE:-} == 1 ]] || podman rmi "$image" >/dev/null 2>&1
    rm -rf -- "$work"
}
trap cleanup EXIT

pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   $*"; }
bad() { fail=$((fail + 1)); echo "FAIL $*"; }
check() { local n=$1; shift; if "$@"; then ok "$n"; else bad "$n"; fi; }

# --- the image: our files, plus fake Windows ------------------------------------
mkdir -p "$work/ctx/fake/mnt/c/Windows/System32" "$work/ctx/fake/opt/fakebin" "$work/ctx/fake/fake-binfmt"
cp -a "$here/rootfs" "$work/ctx/rootfs"
: >"$work/ctx/fake/fake-binfmt/WSLInterop-late"
# What a Windows program does here: record argv, cwd and environment, then act
# as told by files next to the log.
for prog in explorer.exe System32/rundll32.exe System32/cmd.exe; do
    cat >"$work/ctx/fake/mnt/c/Windows/$prog" <<'EOF'
#!/bin/bash
name=${0##*/}
d=/var/tmp/fake
{ printf 'ARGV'; for a in "$@"; do printf '\0%s' "$a"; done; printf '\0CWD\0%s\n' "$PWD"; } >>"$d/$name.log"
env >"$d/$name.env"
if [ -f "$d/$name.noise" ]; then printf '\202\240 cp932 noise\n'; printf '\202\240 cp932 noise\n' >&2; fi
if [ -f "$d/$name.sleep" ]; then sleep "$(cat "$d/$name.sleep")"; fi
exit "$(cat "$d/$name.exit" 2>/dev/null || echo 0)"
EOF
done
cat >"$work/ctx/fake/opt/fakebin/wslpath" <<'EOF'
#!/bin/bash
# -u X:\path -> /mnt/x/path ; -w /mnt/x/path -> X:\path ; -w /other -> \\wsl.localhost\Debian\other
[ -f /var/tmp/fake/wslpath.fail ] && exit 1
case $1 in
    -u) p=$2; d=${p:0:1}; r=${p:2}; r=${r//\\//}; echo "/mnt/${d,,}$r" ;;
    -w) p=$2
        if [[ $p == /mnt/?/* || $p == /mnt/? ]]; then d=${p:5:1}; r=${p:6}; r=${r//\//\\}; echo "${d^^}:${r:-\\}"
        else r=${p//\//\\}; echo "\\\\wsl.localhost\\Debian$r"; fi ;;
    *) exit 1 ;;
esac
EOF
chmod 755 "$work"/ctx/fake/opt/fakebin/wslpath "$work"/ctx/fake/mnt/c/Windows/explorer.exe "$work"/ctx/fake/mnt/c/Windows/System32/*.exe
cat >"$work/ctx/Containerfile" <<EOF
FROM $base
COPY rootfs/ /
RUN /usr/lib/wei/install-opener && apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends sudo >/dev/null 2>&1 && rm -rf /var/lib/apt/lists/*
COPY fake/ /
RUN mkdir -p /var/tmp/fake && chmod 1777 /var/tmp/fake && for f in explorer.exe rundll32.exe cmd.exe; do for x in log env; do : >/var/tmp/fake/\$f.\$x; chmod 666 /var/tmp/fake/\$f.\$x; done; done \
 && useradd -m -u 10000 -s /bin/bash alice && mkdir -p /srv/data && chmod 777 /srv/data && chmod 755 /mnt/c/Windows/explorer.exe /mnt/c/Windows/System32/*.exe
ENV PATH=/usr/local/bin:/opt/fakebin:/usr/sbin:/usr/bin:/sbin:/bin:/mnt/c/Windows/System32:/mnt/c/Windows
ENV WSL_INTEROP=/run/WSL/1_interop WEI_OPEN_BINFMT_DIR=/fake-binfmt
EOF
podman build -q -t "$image" "$work/ctx" >/dev/null || { echo "image build failed" >&2; exit 2; }
podman run -d --name "$prefix-1" "$image" sleep 3600 >/dev/null
CT=$prefix-1

cat >"$work/drive.py" <<'EOF'
import os, pty, select, sys, time
args = sys.argv[1:]
i = args.index('--'); inputs = args[:i]; cmd = args[i + 1:]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(cmd[0], cmd)
out = b''
def pump(t=3.0):
    global out
    end = time.time() + t
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.3)
        if fd in r:
            try:
                d = os.read(fd, 4096)
            except OSError:
                return
            if not d:
                return
            out += d
            end = time.time() + 1.0
        elif out.endswith((b': ', b'password: ')):
            return
for s in inputs:
    pump()
    os.write(fd, s.encode() + b'\n')
pump(4.0)
try:
    while True:
        r, _, _ = select.select([fd], [], [], 2)
        if not r:
            break
        d = os.read(fd, 4096)
        if not d:
            break
        out += d
except OSError:
    pass
_, st = os.waitpid(pid, 0)
sys.stdout.write(out.decode(errors='replace').replace('\r', ''))
print("EXIT", os.waitstatus_to_exitcode(st))
EOF

# --- helpers --------------------------------------------------------------------
# As a user: u USER ENV=... -- command... ; stdout and stderr together, status in RC.
# (the status goes through a file, because callers run u inside $(...))
u() { local user=$1; shift; local -a e=(); while [[ $1 != -- ]]; do e+=(-e "$1"); shift; done; shift
      local o; o=$(podman exec -u "$user" "${e[@]}" "$CT" "$@" 2>&1); echo $? >"$work/rc"; printf '%s' "$o"; }
logclear() { podman exec "$CT" bash -c 'for f in /var/tmp/fake/*; do : >"$f"; done; rm -f /var/tmp/fake/*.exit /var/tmp/fake/*.sleep /var/tmp/fake/*.noise /var/tmp/fake/wslpath.fail /var/tmp/PWNED'; }
# expect_argv PROG CWD ARG...: the last record of the fake program's log is exactly this.
expect_argv() {
    local prog=$1 cwd=$2; shift 2
    podman exec "$CT" tail -n1 "/var/tmp/fake/$prog.log" >"$work/got"
    { printf 'ARGV'; local a; for a in "$@"; do printf '\0%s' "$a"; done; printf '\0CWD\0%s\n' "$cwd"; } >"$work/want"
    cmp -s "$work/got" "$work/want"
}
nrec() { podman exec "$CT" bash -c "wc -l < /var/tmp/fake/$1.log"; }
noneof() { [[ $(nrec rundll32.exe) == 0 && $(nrec explorer.exe) == 0 && $(nrec cmd.exe) == 0 ]]; }
W=/mnt/c/Windows

LOGIN='http://127.0.0.1:8460/#login=Zk3-a_Q9.token+/=abc'

for user in root alice; do
echo "== web addresses, as $user"
home=/srv/data; [[ $user == alice ]] && home=/home/alice
logclear
for entry in browser xdg-open explorer.exe; do
    cmd=/usr/lib/wei/browser
    [[ $entry == xdg-open ]] && cmd=xdg-open
    [[ $entry == explorer.exe ]] && cmd=explorer.exe
    logclear
    out=$(u "$user" -- bash -c "cd $home && $cmd '$LOGIN'"); rc=$(<"$work/rc")
    check "[$user $entry] login link: exit 0, prints nothing" test "$rc" = 0 -a -z "$out"
    check "[$user $entry] login link reaches rundll32 exactly, from the Windows folder" expect_argv rundll32.exe $W url.dll,FileProtocolHandler "$LOGIN"
    check "[$user $entry] the link is not in the Windows program's environment" bash -c '! podman exec "$0" grep -q "token" /var/tmp/fake/rundll32.exe.env' "$CT"
    check "[$user $entry] explorer.exe itself was not started" test "$(nrec explorer.exe)" = 0
done
done

echo "== addresses that must arrive as typed, or encoded"
addr_case() { # addr_case "description" INPUT EXPECTED
    logclear
    local out rc; out=$(u alice -- /usr/lib/wei/browser "$2"); rc=$(<"$work/rc")
    check "$1: exit 0" test "$rc" = 0
    check "$1: arrives as expected" expect_argv rundll32.exe $W url.dll,FileProtocolHandler "$3"
    check "$1: nothing ran (no PWNED)" bash -c '! podman exec "$0" test -e /var/tmp/PWNED' "$CT"
}
addr_case "plain https" 'https://example.com/a/b?x=1&y=2#frag' 'https://example.com/a/b?x=1&y=2#frag'
addr_case "upper-case scheme and host" 'HTTP://Example.COM/Path' 'HTTP://Example.COM/Path'
addr_case "mixed-case https" 'HtTpS://example.com/' 'HtTpS://example.com/'
addr_case "IPv6 host and port" 'http://[::1]:8460/ui/' 'http://[::1]:8460/ui/'
addr_case "mailto" 'mailto:someone@example.com?subject=hi&body=x' 'mailto:someone@example.com?subject=hi&body=x'
addr_case "percent escapes kept" 'https://example.com/a%20b/%E3%81%82?q=%41' 'https://example.com/a%20b/%E3%81%82?q=%41'
addr_case "comma, equals, question mark, semicolon" 'https://example.com/p;a=1,b=2?c=3,4=5' 'https://example.com/p;a=1,b=2?c=3,4=5'
addr_case "space becomes %20" 'https://example.com/a b' 'https://example.com/a%20b'
addr_case "quote becomes %22" 'https://example.com/"x"' 'https://example.com/%22x%22'
addr_case "ampersand, caret, pipe, percent-var, shell syntax" 'https://example.com/?a=1&b=^c|%PATH%;$(touch /var/tmp/PWNED)`touch /var/tmp/PWNED`' 'https://example.com/?a=1&b=%5Ec%7C%25PATH%25;$(touch%20/var/tmp/PWNED)%60touch%20/var/tmp/PWNED%60'
addr_case "backslash, angle brackets, braces" 'https://example.com/\<a>{b}' 'https://example.com/%5C%3Ca%3E%7Bb%7D'
addr_case "non-ASCII (UTF-8) as %XX" 'https://example.com/日本語?q=é' 'https://example.com/%E6%97%A5%E6%9C%AC%E8%AA%9E?q=%C3%A9'
addr_case "a lone % is escaped" 'https://example.com/100%' 'https://example.com/100%25'
addr_case "a % followed by one hex digit" 'https://example.com/%4' 'https://example.com/%254'
addr_case "newline-free long address (2000 bytes)" "https://example.com/$(printf 'a%.0s' $(seq 1 1975))" "https://example.com/$(printf 'a%.0s' $(seq 1 1975))"
addr_case "command substitution text is only text" 'https://example.com/?x=$(id)&y=`id`' 'https://example.com/?x=$(id)&y=%60id%60'

echo "== refused addresses: exit 1, nothing started, no address in the message"
refuse() { # refuse "description" ARG... (run through the browser entry, then xdg-open, then explorer.exe)
    local d=$1; shift
    local entry cmd
    for entry in browser xdg-open explorer.exe; do
        cmd=/usr/lib/wei/browser; [[ $entry == xdg-open ]] && cmd=xdg-open; [[ $entry == explorer.exe ]] && cmd=explorer.exe
        logclear
        local out rc; out=$(u alice -- "$cmd" "$@"); rc=$(<"$work/rc")
        check "$d [$entry]: exit 1" test "$rc" = 1
        check "$d [$entry]: nothing was started" noneof
        check "$d [$entry]: one line, the address not repeated" bash -c '[[ $(wc -l <<<"$0") = 1 || $(wc -l <<<"$0") = 2 ]] && ! grep -qF -e "secret-token" <<<"$0"' "$out"
    done
}
refuse "javascript:" 'javascript:alert(1)//secret-token'
refuse "vbscript:" 'vbscript:msgbox(1)'
refuse "ms-msdt:" 'ms-msdt:/id PCWDiagnostic /skip force /param "IT_RebrowseForFile=?"'
refuse "ms-settings:" 'ms-settings:network'
refuse "search-ms:" 'search-ms:query=secret-token&crumb=location:\\attacker\share'
refuse "file: with a host" 'file://attacker.example/share/secret-token.txt'
refuse "file: with a UNC-style host" 'file://evil/c$/secret-token'
refuse "ftp:" 'ftp://example.com/secret-token'
refuse "data:" 'data:text/html,secret-token'
refuse "shell:" 'shell:Startup'
refuse "ssh:" 'ssh://example.com/secret-token'
refuse "windows drive path as scheme c:" 'C:\Windows\System32\calc.exe'
refuse "leading dash" '-secret-token'
refuse "leading dash, option-looking" '-ohttps://example.com/secret-token'
refuse "newline in address" $'https://example.com/\nsecret-token'
refuse "carriage return" $'https://example.com/\rsecret-token'
refuse "escape character" $'https://example.com/\x1b[31msecret-token'
refuse "tab" $'https://example.com/\tsecret-token'
refuse "DEL" $'https://example.com/\x7fsecret-token'
refuse "C1 control (U+0085)" $'https://example.com/\xc2\x85secret-token'
refuse "http without host" 'http:///secret-token'
refuse "http without //" 'http:example.com/secret-token'
refuse "empty mailto" 'mailto:'
refuse "too long (3000 bytes)" "https://example.com/secret-token$(printf 'a%.0s' $(seq 1 3000))"
refuse "empty argument" ''
refuse "unknown option" '--frobnicate'
refuse "two arguments" 'https://example.com/a' 'https://example.com/secret-token'

echo "== usage"
for cmd in /usr/lib/wei/browser xdg-open explorer.exe; do
    out=$(u alice -- "$cmd" --help); check "$cmd --help: exit 0" test "$(<"$work/rc")" = 0
done
out=$(u alice -- xdg-open); check "xdg-open without argument: exit 1" test "$(<"$work/rc")" = 1
out=$(u alice -- xdg-open --version); check "xdg-open --version: exit 0" test "$(<"$work/rc")" = 0
logclear; out=$(u alice -- xdg-open -- '-x'); check "xdg-open -- -x: still refused (leading dash)" test "$(<"$work/rc")" = 1

echo "== folders and files"
podman exec "$CT" bash -c 'mkdir -p "/srv/data/日本語 folder/sub" /mnt/c/Users/x\ y && echo hi >"/srv/data/日本語 folder/ファイル 1.pdf" && echo x >/srv/data/plain.txt && echo x > "/srv/data/a b.html" && echo x >/srv/data/page.html && echo x >"/mnt/c/Users/x y/doc #1.pdf" && ln -s plain.txt /srv/data/link.txt && chmod -R a+rwX /srv/data /mnt/c/Users'
logclear; out=$(u alice -- xdg-open '/srv/data/日本語 folder'); rc=$(<"$work/rc")
check "folder: exit 0, silent" test "$rc" = 0 -a -z "$out"
check "folder: explorer gets wslpath -w, one argument, spaces and Japanese intact" expect_argv explorer.exe $W '\\wsl.localhost\Debian\srv\data\日本語 folder'
check "folder: rundll32 not used" test "$(nrec rundll32.exe)" = 0
logclear; out=$(u alice -- xdg-open '/mnt/c/Users/x y'); check "folder on C: gets a drive path" expect_argv explorer.exe $W 'C:\Users\x y'
logclear; out=$(u alice -- bash -c 'cd /srv/data && xdg-open "日本語 folder/sub"'); check "relative folder (cwd is a Linux path), cwd for Windows is the Windows folder" expect_argv explorer.exe $W '\\wsl.localhost\Debian\srv\data\日本語 folder\sub'
logclear; out=$(u alice -- xdg-open '/srv/data/日本語 folder/ファイル 1.pdf'); rc=$(<"$work/rc")
check "file: exit 0" test "$rc" = 0 -a -z "$out"
check "file: rundll32 gets a file: URL, percent-encoded, no space, no non-ASCII" expect_argv rundll32.exe $W url.dll,FileProtocolHandler 'file://wsl.localhost/Debian/srv/data/%E6%97%A5%E6%9C%AC%E8%AA%9E%20folder/%E3%83%95%E3%82%A1%E3%82%A4%E3%83%AB%201.pdf'
logclear; out=$(u alice -- xdg-open '/mnt/c/Users/x y/doc #1.pdf'); check "file on C: with a space and #" expect_argv rundll32.exe $W url.dll,FileProtocolHandler 'file:///C:/Users/x%20y/doc%20%231.pdf'
logclear; out=$(u alice -- xdg-open /srv/data/link.txt); check "a symlink to a safe file opens" test "$(<"$work/rc")" = 0
echo "-- file: addresses"
logclear; out=$(u alice -- xdg-open 'file:///srv/data/plain.txt'); check "file:///path" test "$(<"$work/rc")" = 0 -a "$(nrec rundll32.exe)" = 1
logclear; out=$(u alice -- xdg-open 'file://localhost/srv/data/plain.txt'); check "file://localhost/path" test "$(<"$work/rc")" = 0 -a "$(nrec rundll32.exe)" = 1
logclear; out=$(u alice -- xdg-open 'file:/srv/data/plain.txt'); check "file:/path" test "$(<"$work/rc")" = 0 -a "$(nrec rundll32.exe)" = 1
logclear; out=$(u alice -- xdg-open 'FILE:///srv/data/plain.txt'); check "FILE:///path (upper case)" test "$(<"$work/rc")" = 0 -a "$(nrec rundll32.exe)" = 1
logclear; out=$(u alice -- xdg-open 'file:///srv/data/%E6%97%A5%E6%9C%AC%E8%AA%9E%20folder/%E3%83%95%E3%82%A1%E3%82%A4%E3%83%AB%201.pdf#page=2'); rc=$(<"$work/rc")
check "file: percent-decoded, fragment ignored" test "$rc" = 0
check "file: decoded path found the Japanese file" expect_argv rundll32.exe $W url.dll,FileProtocolHandler 'file://wsl.localhost/Debian/srv/data/%E6%97%A5%E6%9C%AC%E8%AA%9E%20folder/%E3%83%95%E3%82%A1%E3%82%A4%E3%83%AB%201.pdf'
logclear; out=$(u alice -- xdg-open 'file:///srv/data/%E6%97%A5%E6%9C%AC%E8%AA%9E%20folder'); check "file: URL of a folder opens Explorer" expect_argv explorer.exe $W '\\wsl.localhost\Debian\srv\data\日本語 folder'
logclear; out=$(u alice -- xdg-open 'file:///srv/data/%00evil'); check "file: with %00 refused (1)" test "$(<"$work/rc")" = 1 -a "$(nrec rundll32.exe)" = 0
logclear; out=$(u alice -- xdg-open 'file:///srv/data/nothing-here'); check "file: missing: exit 2" test "$(<"$work/rc")" = 2
logclear; out=$(u alice -- xdg-open 'file://attacker/x/y.txt'); check "file: with host: refused (1)" test "$(<"$work/rc")" = 1 -a "$(nrec rundll32.exe)" = 0
logclear; out=$(u alice -- xdg-open 'file://'); check "file:// alone: refused (1)" test "$(<"$work/rc")" = 1
logclear; out=$(u alice -- xdg-open 'file:relative/path'); check "file: with a relative path: refused (1)" test "$(<"$work/rc")" = 1
logclear; out=$(u alice -- xdg-open /srv/data/does-not-exist.pdf); check "missing file: exit 2" test "$(<"$work/rc")" = 2 -a "$(nrec rundll32.exe)" = 0
echo "-- files Windows would run"
for name in a.exe A.EXE a.bat a.cmd a.com a.ps1 a.vbs a.js a.msi a.lnk a.url a.scr a.hta a.reg a.jar a.cpl a.dll a.wsf a.psm1 a.sh a.py a.docm a.chm 'a.exe.' 'a.exe ' 'a.exe. .' 'a.Exe...' 'a.txt:evil.exe' 'a.search-ms' 'a.appx' 'a.settingcontent-ms'; do
    podman exec "$CT" bash -c 'printf x >"/srv/data/$0"; chmod 666 "/srv/data/$0"' "$name"
    logclear; out=$(u alice -- xdg-open "/srv/data/$name")
    check "refused: '$name' (exit 1, nothing started)" test "$(<"$work/rc")" = 1 -a "$(nrec rundll32.exe)" = 0 -a "$(nrec explorer.exe)" = 0
done
podman exec "$CT" bash -c 'ln -s a.exe /srv/data/innocent.txt'
logclear; out=$(u alice -- xdg-open /srv/data/innocent.txt); check "refused: innocent.txt that links to a.exe" test "$(<"$work/rc")" = 1 -a "$(nrec rundll32.exe)" = 0
podman exec "$CT" bash -c 'ln -s plain.txt /srv/data/sneaky.exe'
logclear; out=$(u alice -- xdg-open /srv/data/sneaky.exe); check "refused: sneaky.exe (a link, by its own name)" test "$(<"$work/rc")" = 1
logclear; out=$(u alice -- bash -c 'cd /srv/data && xdg-open plain.txt'); check "relative file path" test "$(<"$work/rc")" = 0 -a "$(nrec rundll32.exe)" = 1
echo "-- the browser entry and .html files"
logclear; out=$(u alice -- /usr/lib/wei/browser /srv/data/page.html); check "browser: .html file opens" test "$(<"$work/rc")" = 0 -a "$(nrec rundll32.exe)" = 1
logclear; out=$(u alice -- /usr/lib/wei/browser 'file:///srv/data/a%20b.html'); check "browser: file: URL of an .html file opens" expect_argv rundll32.exe $W url.dll,FileProtocolHandler 'file://wsl.localhost/Debian/srv/data/a%20b.html'
logclear; out=$(u alice -- /usr/lib/wei/browser /srv/data/plain.txt); check "browser: a .txt file is refused (1)" test "$(<"$work/rc")" = 1 -a "$(nrec rundll32.exe)" = 0
logclear; out=$(u alice -- /usr/lib/wei/browser /srv/data); check "browser: a folder is refused (1)" test "$(<"$work/rc")" = 1 -a "$(nrec explorer.exe)" = 0
logclear; out=$(u alice -- /usr/lib/wei/browser /srv/data/a.exe); check "browser: an .exe is refused (1)" test "$(<"$work/rc")" = 1

echo "== explorer.exe"
logclear; out=$(u alice -- bash -c 'cd /home/alice && explorer.exe'); check "no arguments: real explorer without arguments, cwd Windows folder" expect_argv explorer.exe $W
check "no arguments: exit 0 although the fake returned 0" test "$(<"$work/rc")" = 0
podman exec "$CT" bash -c 'echo 1 >/var/tmp/fake/explorer.exe.exit'
logclear; podman exec "$CT" bash -c 'echo 1 >/var/tmp/fake/explorer.exe.exit'
out=$(u alice -- bash -c 'cd /srv/data && explorer.exe .'); rc=$(<"$work/rc")
check ". : the real explorer returned 1, the shim exits 0" test "$rc" = 0
check ". : the current Linux folder, translated" expect_argv explorer.exe $W '\\wsl.localhost\Debian\srv\data'
logclear; podman exec "$CT" bash -c 'echo 1 >/var/tmp/fake/explorer.exe.exit'
out=$(u alice -- explorer.exe 'C:\Windows'); check "Windows path as it is" expect_argv explorer.exe $W 'C:\Windows'
out=$(u alice -- explorer.exe '\\server\share\x'); check "UNC path as it is (the user's own argument)" expect_argv explorer.exe $W '\\server\share\x'
out=$(u alice -- explorer.exe '/srv/data/日本語 folder'); check "Linux path" expect_argv explorer.exe $W '\\wsl.localhost\Debian\srv\data\日本語 folder'
out=$(u alice -- explorer.exe '/select,/srv/data/plain.txt'); check "/select,LINUXPATH" expect_argv explorer.exe $W '/select,\\wsl.localhost\Debian\srv\data\plain.txt'
out=$(u alice -- explorer.exe '/SELECT,/mnt/c/Users/x y/doc #1.pdf'); check "/SELECT,PATH on C:, upper case option kept" expect_argv explorer.exe $W '/SELECT,C:\Users\x y\doc #1.pdf'
out=$(u alice -- explorer.exe '/e,/srv/data'); check "/e,LINUXPATH" expect_argv explorer.exe $W '/e,\\wsl.localhost\Debian\srv\data'
out=$(u alice -- explorer.exe '/select,' /srv/data/plain.txt); check "/select, with the path in the next argument" expect_argv explorer.exe $W '/select,\\wsl.localhost\Debian\srv\data\plain.txt'
out=$(u alice -- explorer.exe '/select,C:\Windows\notepad.exe'); check "/select,WINDOWSPATH" expect_argv explorer.exe $W '/select,C:\Windows\notepad.exe'
out=$(u alice -- explorer.exe /srv/data/missing); check "missing Linux path: exit 2" test "$(<"$work/rc")" = 2
out=$(u alice -- explorer.exe '/select,/srv/data/missing'); check "/select,missing: exit 2" test "$(<"$work/rc")" = 2
logclear
out=$(u alice -- explorer.exe 'https://example.com/a?b=1&c=2#d'); rc=$(<"$work/rc")
check "web address through rundll32, exit 0 (not the real explorer, which would mishandle it)" test "$rc" = 0 -a "$(nrec explorer.exe)" = 0
check "web address arrives exactly" expect_argv rundll32.exe $W url.dll,FileProtocolHandler 'https://example.com/a?b=1&c=2#d'
logclear; podman exec "$CT" bash -c 'echo 2 >/var/tmp/fake/explorer.exe.exit'
out=$(u alice -- explorer.exe /srv/data); check "the real explorer failing (2): exit 4" test "$(<"$work/rc")" = 4
logclear
out=$(u alice -- explorer.exe -x); check "unknown option: exit 1" test "$(<"$work/rc")" = 1
logclear; out=$(u alice -- explorer.exe /srv/data/a.exe); check "explorer.exe of a Linux .exe is refused (1), nothing started" test "$(<"$work/rc")" = 1 -a "$(nrec explorer.exe)" = 0
logclear; out=$(u alice -- explorer.exe '/select,/srv/data/a.exe'); check "explorer.exe /select, of a .exe only selects it" test "$(<"$work/rc")" = 0 -a "$(nrec explorer.exe)" = 1
echo "-- the shim never calls itself: the Windows folder from wslpath, or from PATH without it"
logclear; podman exec "$CT" bash -c 'echo 1 >/var/tmp/fake/explorer.exe.exit'
out=$(u alice PATH=/usr/local/bin:/usr/bin:/bin:/mnt/c/Windows/System32:/mnt/c/Windows -- explorer.exe); rc=$(<"$work/rc")
check "no wslpath in PATH: found Windows in PATH, ran the real explorer once" test "$rc" = 0 -a "$(nrec explorer.exe)" = 1
logclear
out=$(u alice PATH=/usr/local/bin:/usr/bin:/bin:/mnt/c/Windows/System32 -- /usr/lib/wei/browser 'https://example.com/'); rc=$(<"$work/rc")
check "no wslpath, Windows only as System32 in PATH: rundll32 found" test "$rc" = 0 -a "$(nrec rundll32.exe)" = 1
logclear
out=$(u alice PATH=/usr/local/bin:/usr/bin:/bin -- explorer.exe); check "no Windows anywhere: exit 3, clear line" test "$(<"$work/rc")" = 3 -a "$(wc -l <<<"$out")" = 1
echo "-- another drive letter: wslpath says where"
podman exec "$CT" bash -c 'mkdir -p /mnt/d/Windows/System32 && cp /mnt/c/Windows/explorer.exe /mnt/d/Windows/ && cp /mnt/c/Windows/System32/rundll32.exe /mnt/d/Windows/System32/ && mv /mnt/c/Windows /mnt/c/Windows.off'
logclear; out=$(u alice -- /usr/lib/wei/browser 'https://example.com/'); check "Windows on D: found with wslpath" expect_argv rundll32.exe /mnt/d/Windows url.dll,FileProtocolHandler 'https://example.com/'
podman exec "$CT" bash -c 'rm -rf /mnt/d/Windows; mv /mnt/c/Windows.off /mnt/c/Windows'

echo "== failures"
logclear; podman exec "$CT" bash -c 'echo 7 >/var/tmp/fake/rundll32.exe.exit'
out=$(u alice -- /usr/lib/wei/browser 'https://example.com/secret-token'); rc=$(<"$work/rc")
check "Windows says failure: exit 4, one line, address not shown" bash -c '[[ $1 = 4 && $(wc -l <<<"$0") = 1 ]] && ! grep -q secret-token <<<"$0"' "$out" "$rc"
logclear; podman exec "$CT" bash -c 'echo 5 >/var/tmp/fake/rundll32.exe.sleep'
start=$SECONDS; out=$(u alice WEI_OPEN_TIMEOUT=1 -- /usr/lib/wei/browser 'https://example.com/'); rc=$(<"$work/rc")
check "Windows does not answer: exit 4 after the timeout, not after the sleep" test "$rc" = 4 -a $((SECONDS - start)) -le 4
logclear; podman exec "$CT" bash -c 'echo 1 >/var/tmp/fake/rundll32.exe.noise; touch /var/tmp/fake/rundll32.exe.noise'
out=$(u alice -- /usr/lib/wei/browser 'https://example.com/'); check "cp932 output of the Windows program is dropped" test "$(<"$work/rc")" = 0 -a -z "$out"
logclear
for entry in /usr/lib/wei/browser xdg-open explorer.exe; do
    out=$(u alice WSL_INTEROP= -- "$entry" 'https://example.com/secret-token'); rc=$(<"$work/rc")
    check "no WSL_INTEROP [$entry]: exit 3, one line" test "$rc" = 3 -a "$(wc -l <<<"$out")" = 1
    check "no WSL_INTEROP [$entry]: says why, no address, started nothing" bash -c 'grep -q WSL_INTEROP <<<"$0" && ! grep -q secret-token <<<"$0"' "$out"
done
out=$(u alice WEI_OPEN_BINFMT_DIR=/nonexistent -- xdg-open 'https://example.com/'); check "interop off in wsl.conf (no binfmt entry): exit 3" test "$(<"$work/rc")" = 3 -a "$(wc -l <<<"$out")" = 1
check "nothing was started without interop" noneof
podman exec "$CT" touch /var/tmp/fake/wslpath.fail
out=$(u alice -- xdg-open /srv/data); check "wslpath failing for a folder: exit 3" test "$(<"$work/rc")" = 3
logclear
echo "-- the address on a terminal only (not for the browser entry)"
tout=$(python3 -I "$work/drive.py" -- podman exec -t -e WSL_INTEROP= "$CT" xdg-open 'https://example.com/shown-on-tty')
check "xdg-open without interop on a terminal: shows the address" grep -q 'shown-on-tty' <<<"$tout"
tout=$(python3 -I "$work/drive.py" -- podman exec -t -e WSL_INTEROP= "$CT" /usr/lib/wei/browser 'https://example.com/shown-on-tty')
check "browser entry without interop on a terminal: never shows it" bash -c '! grep -q shown-on-tty <<<"$0" && grep -q "^EXIT 3" <<<"$0"' "$tout"
out=$(u alice WSL_INTEROP= -- xdg-open 'https://example.com/not-on-pipe'); check "xdg-open without interop, no terminal: no address" bash -c '! grep -q not-on-pipe <<<"$0"' "$out"

echo "== the address leaves no trace"
logclear
out=$(u root -- /usr/lib/wei/browser 'https://example.com/#login=TRACE-ME-12345')
check "not in any file outside the fake program's own log" bash -c '! podman exec "$0" grep -rIl --exclude-dir=proc --exclude-dir=sys --exclude-dir=fake --exclude-dir=dev TRACE-ME-12345 /tmp /var /home /root /run /etc 2>/dev/null | grep -q .' "$CT"
check "not in the Windows program's environment" bash -c '! podman exec "$0" grep -q TRACE-ME /var/tmp/fake/rundll32.exe.env' "$CT"
start=$SECONDS; out=$(u alice -- /usr/lib/wei/browser 'https://example.com/'); check "returns quickly" test $((SECONDS - start)) -le 3

echo "== \$BROWSER is set where it can be"
b() { u "$@"; }
out=$(u root -- bash -lc 'echo $BROWSER'); check "login shell (root)" test "$out" = /usr/lib/wei/browser
out=$(u alice -- bash -lc 'echo $BROWSER'); check "login shell (alice)" test "$out" = /usr/lib/wei/browser
out=$(u root -- su - alice -c 'echo $BROWSER'); check "su - USER" test "$out" = /usr/lib/wei/browser
out=$(podman exec -u root "$CT" su - -c 'echo $BROWSER'); check "su - (root)" test "$out" = /usr/lib/wei/browser
out=$(u alice -- bash -ic 'echo $BROWSER' | tail -n1); check "interactive non-login bash" test "$out" = /usr/lib/wei/browser
out=$(u root -- bash -ic 'echo $BROWSER' | tail -n1); check "interactive non-login bash (root)" test "$out" = /usr/lib/wei/browser
out=$(u alice BROWSER=mine -- bash -lc 'echo $BROWSER'); check "a value already set is kept (login)" test "$out" = mine
out=$(u alice BROWSER=mine -- bash -ic 'echo $BROWSER' | tail -n1); check "a value already set is kept (interactive)" test "$out" = mine
out=$(u alice -- env -i HOME=/home/alice bash -c 'echo "[$BROWSER]"'); check "non-interactive, empty environment (wsl -e cmd): not set, and cannot be" test "$out" = '[]'
out=$(u alice -- bash -c 'cat /etc/environment.d/90-wei-browser.conf | grep -c ^BROWSER=/usr/lib/wei/browser$'); check "systemd user sessions get it from environment.d" test "$out" = 1
out=$(u alice -- bash -c 'readlink -f "$(command -v xdg-open)" "$(command -v explorer.exe)" /usr/lib/wei/browser /etc/alternatives/www-browser /etc/alternatives/x-www-browser | sort -u'); check "all links lead to the one script; www-browser and x-www-browser alternatives are ours" test "$out" = /usr/lib/wei/open
out=$(u alice -- bash -c 'update-alternatives --query x-www-browser | grep -E "^(Status|Value)"'); check "x-www-browser alternative is ours" grep -q 'Value: /usr/lib/wei/browser' <<<"$out"
out=$(u alice -- bash -c 'BROWSER=/usr/lib/wei/browser; "$BROWSER" "https://example.com/via-env"; echo $?'); check "\$BROWSER used like a program (no shell, address last)" test "$out" = 0

echo
echo "passed: $pass, failed: $fail"
[[ $fail == 0 ]]
