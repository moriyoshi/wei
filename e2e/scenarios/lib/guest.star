# Helpers that look inside a machine from outside, through Incus (guest_exec).
# A scenario that loads this file must say requires("incus").

def count_runs(env, machine, name):
    """How many times counter_script(name) has run in the machine."""
    out = guest_exec(env, machine, "test -f /var/lib/e2e/{n} && wc -l < /var/lib/e2e/{n} || echo 0".format(n = name))["output"]
    return int(out.strip())

def guest_http_get(env, machine, host, port):
    """Fetch / from inside a machine with bash alone, retrying for a minute."""
    script = """for i in $(seq 1 60); do
  if exec 3<>/dev/tcp/{host}/{port}; then
    printf 'GET / HTTP/1.0\\r\\nHost: x\\r\\n\\r\\n' >&3
    cat <&3
    exit 0
  fi
  sleep 1
done
echo "could not connect to {host}:{port}" >&2
exit 1
""".format(host = host, port = port)
    return guest_exec(env, machine, "bash -c " + _q(script))["output"]

def _q(s):
    return "'" + s.replace("'", "'\\''") + "'"
