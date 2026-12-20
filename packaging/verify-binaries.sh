#!/bin/bash
# Runs the programs of a finished package and checks what they do. Used on what is
# taken out of the .deb (packaging/deb/verify.sh) and out of the WSL archive
# (packaging/wsl/verify-tar.py), so that both are known to ship the same thing.
#
#   packaging/verify-binaries.sh DAEMON CLI
#
# It starts the daemon without Incus, as an ordinary user, on a loopback port, in a
# folder of its own; nothing outside that folder and no machine is touched. It checks:
#   * the daemon refuses --fake-engine (a release build has no fake engine);
#   * the web UI is served, with a content security policy that lets the screen viewer
#     run (WebAssembly, and a worker from our own origin) and nothing broader;
#   * the viewer's WebAssembly file and its worker are in the UI and are served, the
#     wasm with the right type and gzipped on request;
#   * the command line prints its version, its MCP help and its completion scripts;
#   * the command line reads a Vagrantfile with no Ruby on the computer (PATH is empty
#     but for the program itself), and says so when the Vagrantfile is wrong.
# Needs: curl, grep, od, and a free port on 127.0.0.1.
set -eu

daemon=$(readlink -f -- "${1:?usage: verify-binaries.sh DAEMON CLI}")
cli=$(readlink -f -- "${2:?usage: verify-binaries.sh DAEMON CLI}")
failures=0
check() { # check "what" command...
    desc=$1; shift
    if "$@" >"$work/out" 2>&1; then
        echo "ok   $desc"
    else
        echo "FAIL $desc"
        sed 's/^/       /' "$work/out" | head -20
        failures=$((failures + 1))
    fi
}

work=$(mktemp -d "${TMPDIR:-/tmp}/wei-verify.XXXXXX")
pid=
cleanup() {
    [ -z "$pid" ] || kill "$pid" 2>/dev/null || true
    [ -z "$pid" ] || wait "$pid" 2>/dev/null || true
    rm -rf -- "$work"
}
trap cleanup EXIT INT TERM
chmod +x "$daemon" "$cli"

# --- the daemon is not a fake -------------------------------------------------------
check "the daemon prints its version" sh -c '"$0" version | grep -q wei' "$daemon"
fake_refused() {
    ! "$daemon" serve --fake-engine --config "" --socket "$work/f.sock" --state-dir "$work/fs" \
        --socket-group "" --incus-socket "$work/none" --marker-root "$work/fm" --ui-listen 127.0.0.1:0 \
        >"$work/fake.out" 2>&1 &&
        grep -q "no fake engine" "$work/fake.out"
}
check "serve --fake-engine is refused" fake_refused

# --- run it ---------------------------------------------------------------------------
# A free port: try a few in the dynamic range.
port=
for p in $(od -An -N12 -tu2 /dev/urandom); do
    p=$((20000 + p % 40000))
    if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then port=$p; break; fi
done
[ -n "$port" ] || { echo "verify-binaries.sh: no free port found" >&2; exit 1; }
mkdir -p "$work/root"
"$daemon" serve --config "" --socket "$work/api.sock" --state-dir "$work/state" --socket-group "" \
    --incus-socket "$work/no-incus.sock" --marker-root "$work/root" --ui-listen "127.0.0.1:$port" \
    >"$work/daemon.log" 2>&1 &
pid=$!
up=
for _ in $(seq 1 100); do
    if curl -fsS -o /dev/null "http://127.0.0.1:$port/" 2>/dev/null; then up=1; break; fi
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
done
if [ -z "$up" ]; then
    echo "FAIL the daemon did not serve the web UI; its log:"
    sed 's/^/       /' "$work/daemon.log" | head -20
    exit 1
fi
base=http://127.0.0.1:$port

csp=$(curl -fsS -D - -o /dev/null "$base/" | tr -d '\r' | sed -n 's/^[Cc]ontent-[Ss]ecurity-[Pp]olicy: //p')
has() { printf '%s\n' "$csp" | grep -qF -- "$1"; }
check "the page has a content security policy" test -n "$csp"
check "script-src has 'wasm-unsafe-eval' and 'self'" has "script-src 'self' 'wasm-unsafe-eval'"
check "the policy lets a worker run from our origin: worker-src 'self'" has "worker-src 'self'"
check "the policy does not allow 'unsafe-eval' or a blob: worker" sh -c \
    '! printf "%s\n" "$0" | sed "s/wasm-unsafe-eval//g" | grep -q "unsafe-eval" && ! printf "%s\n" "$0" | grep -q "blob:"' "$csp"
check "the policy does not allow other origins to be connected to" sh -c \
    '! printf "%s\n" "$0" | grep -Eq "(connect|script|default)-src[^;]*(\*|https?:)"' "$csp"

# The files of the viewer: the daemon's UI is embedded, so their names are in the binary.
wasm=$(grep -aEo 'assets/screen-[A-Za-z0-9_-]+\.wasm' "$daemon" | sort -u | head -n 1)
worker=$(grep -aEo 'assets/worker-[A-Za-z0-9_-]+\.js' "$daemon" | sort -u | head -n 1)
check "the web UI has the screen viewer's WebAssembly file ($wasm)" test -n "$wasm"
check "the web UI has the screen viewer's worker ($worker)" test -n "$worker"
if [ -n "$wasm" ]; then
    check "the wasm file is served as application/wasm" sh -c \
        'curl -fsS -D - -o /dev/null "$0/$1" | tr -d "\r" | grep -iq "^content-type: application/wasm"' "$base" "$wasm"
    check "the wasm file starts with the WebAssembly magic" sh -c \
        '[ "$(curl -fsS "$0/$1" | head -c 4 | od -An -tx1 | tr -d " \n")" = 0061736d ]' "$base" "$wasm"
    check "the wasm file is gzipped when asked, and smaller" sh -c \
        'h=$(curl -fsS -H "Accept-Encoding: gzip" -D - -o "$2" "$0/$1" | tr -d "\r"); printf "%s\n" "$h" | grep -iq "^content-encoding: gzip" &&
         [ "$(wc -c <"$2")" -lt 2000000 ] && gzip -t "$2"' "$base" "$wasm" "$work/screen.wasm.gz"
fi
if [ -n "$worker" ]; then
    check "the worker is served as JavaScript" sh -c \
        'curl -fsS -D - -o /dev/null "$0/$1" | tr -d "\r" | grep -iEq "^content-type: (text|application)/javascript"' "$base" "$worker"
fi
if [ -n "$worker" ] && [ -n "$wasm" ]; then
    check "the worker holds Go's loader and names the wasm file" sh -c \
        'curl -fsS "$0/$1" >"$4" && grep -q "importObject" "$4" && grep -qF "${2#assets/}" "$4"' "$base" "$worker" "$wasm" x "$work/worker.js"
fi
check "the API is not on the web listener without a login (login links are refused)" sh -c \
    '[ "$(curl -s -o /dev/null -w "%{http_code}" -X POST "$0/wei/1.0/login-links")" = 403 ]' "$base"
check "a request with a foreign Host header is refused" sh -c \
    '[ "$(curl -s -o /dev/null -w "%{http_code}" -H "Host: example.com" "$0/")" = 403 ]' "$base"

# --- the command line --------------------------------------------------------------------------
check "the command line prints its version" sh -c '"$0" --version | grep -q "^wei "' "$cli"
check "mcp --help works and names the server" sh -c '"$0" mcp --help | grep -q "Model Context Protocol"' "$cli"
check "completion bash and zsh print a script" sh -c '"$0" completion bash | grep -q "complete -F" && "$0" completion zsh | grep -q "complete -F"' "$cli"
mkdir -p "$work/vf" "$work/vfbad" "$work/empty"
cat >"$work/vf/Vagrantfile" <<'VF'
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13"
  config.vm.hostname = "web"
  config.vm.provision "shell", inline: "echo hi"
end
VF
printf 'raise "boom"\n' >"$work/vfbad/Vagrantfile"
# PATH holds nothing, so there is no ruby to find, and HOME is a folder without gems.
noruby() { # noruby DIR PROGRAM args...
    d=$1; shift
    (cd "$d" && env -i PATH="$work/empty" HOME="$work/empty" "$@")
}
check "no Ruby is on PATH in this check" sh -c '! PATH="$0" command -v ruby' "$work/empty"
check "validate reads a Vagrantfile with no Ruby on the computer (the built-in Ruby)" noruby "$work/vf" "$cli" validate
bad_reported() {
    out=$(noruby "$work/vfbad" "$cli" validate 2>&1) && return 1
    printf '%s\n' "$out"
    printf '%s\n' "$out" | grep -q "boom" && printf '%s\n' "$out" | grep -q "Vagrantfile:1"
}
check "a Vagrantfile that raises is reported with its line, and validate fails" bad_reported

if [ "$failures" -ne 0 ]; then
    echo "verify-binaries.sh: $failures check(s) failed"
    exit 1
fi
echo "verify-binaries.sh: all checks passed"
