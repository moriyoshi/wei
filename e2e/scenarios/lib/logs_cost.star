# What logs cost in the machines: the processor time of the journalctl and the agent in each of them.

# User and system time, in ticks of 10 ms, of the processes of the machine whose names are journalctl or the agent
# (the name of a process is cut at 15 characters), and the largest resident size of one of them in KiB.
GUEST = """
t=0; rss=0
for p in /proc/[0-9]*; do
  s=$(cat $p/stat 2>/dev/null) || continue
  c=${s#*(}; c=${c%%)*}
  case "$c" in journalctl|wei) ;; *) continue ;; esac
  rest=${s##*) }
  set -- $rest
  t=$((t + ${12} + ${13}))
  r=$(awk '/^VmRSS:/ {print $2}' $p/status 2>/dev/null); [ -n "$r" ] && [ "$r" -gt "$rss" ] && rss=$r
done
echo "$t $rss"
"""

def guest_ticks(env, machines):
    """(ticks, largest resident KiB) over the machines."""
    total, rss = 0, 0
    for m in machines:
        f = guest_exec(env, m, GUEST)["output"].strip().split("\n")[-1].split(" ")
        total += int(f[0])
        rss = max(rss, int(f[1]))
    return (total, rss)
