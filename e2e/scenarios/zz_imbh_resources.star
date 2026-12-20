describe("TEMPORARY measuring scenario for the memory and CPU of the imbh plugin container (deleted after the measurement).")
targets("podman")
requires("incus", "daemon-config")

load("lib/spec.star", "machine")
load("lib/logs.star", "logs_base", "logs_set", "logs_status", "numbered", "wait_records", "wait_state", "logs_all")
load("lib/logs_plugin.star", "NAME", "store_container", "store_off", "store_on", "store_pids", "store_up")
load("lib/plugin.star", "ppath", "pwait")

QUICK = False      # debugging the mechanics
N = 5              # machines
BUILD_SECS = 20 if QUICK else 240
RUN_SECS = 15 if QUICK else 60
# (name, container memory MiB, buffer MiB, cpu allowance or "", machines loaded, build the store first, numbered lines, kind)
# kind "mem": unlimited CPU, the caps for 60 s, reads, reads with ingest. kind "cpu": 1 CPU, a typical load, a medium one, the caps for 60 s and how long it takes to drain.
PLAN = [
    ("B0 build the store at cap768 (derived buffers 192)", 768, 0, "", N, True, False, "build"),
    ("Z cap128 (derived buffers 32), drain after OOM", 128, 0, "", N, False, True, "mem"),
]
if QUICK:
    PLAN = PLAN[:1]

SAMP = """#!/bin/sh
out=$1
: > $out
while :; do
  p=$(pgrep -x imbh | head -1)
  rss=0; hwm=0
  if [ -n "$p" ]; then
    rss=$(grep VmRSS /proc/$p/status | tr -s ' ' | cut -d' ' -f2)
    hwm=$(grep VmHWM /proc/$p/status | tr -s ' ' | cut -d' ' -f2)
  fi
  cur=$(cat /sys/fs/cgroup/memory.current)
  anon=$(grep '^anon ' /sys/fs/cgroup/memory.stat | cut -d' ' -f2)
  file=$(grep '^file ' /sys/fs/cgroup/memory.stat | cut -d' ' -f2)
  cpu=$(grep '^usage_usec' /sys/fs/cgroup/cpu.stat | cut -d' ' -f2)
  up=$(cut -d' ' -f1 /proc/uptime)
  echo "$up $cur $anon $file $rss $hwm $cpu" >> $out
  sleep 1
done
"""

LOAD = """#!/bin/bash
# usage: load.sh SECONDS JOURNAL_PER_SEC OTLP(0/1) LOGS_PER_SEC SPANS_PER_SEC
export LC_ALL=C
T=$1; JR=$2; OT=$3; LG=$4; SP=$5
line=$(printf 'x%.0s' $(seq 1 100))
post() {
  exec 3<>/dev/tcp/127.0.0.1/4318
  printf 'POST %s HTTP/1.1\\r\\nHost: x\\r\\nContent-Type: application/json\\r\\nContent-Length: %d\\r\\nConnection: close\\r\\n\\r\\n%s' "$1" "${#2}" "$2" >&3
  head -n1 <&3
  exec 3<&-
}
RES='"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"load"}}]}'
ok=0; bad=0; batches=0
end=$((SECONDS+T))
while [ $SECONDS -lt $end ]; do
  s=$SECONDS
  if [ "$JR" -gt 0 ]; then seq 1 $JR | sed "s/^/load $RANDOM $line /" | systemd-cat -t load; fi
  if [ "$OT" = 1 ]; then
    now=$(date +%s%N)
    recs=""
    for ((i=0;i<LG;i++)); do recs+=',{"timeUnixNano":"'$now'","severityNumber":9,"body":{"stringValue":"otlp log '$i' '$line'"},"attributes":[{"key":"k","value":{"stringValue":"v'$((i%40))'"}},{"key":"seq","value":{"intValue":"'$i'"}}]}'; done
    r1=$(post /v1/logs '{"resourceLogs":[{'"$RES"',"scopeLogs":[{"logRecords":['"${recs:1}"']}]}]}')
    spans=""
    for ((i=0;i<SP;i++)); do
      if ((i%6==0)); then printf -v tid '%08x%08x%08x%08x' $RANDOM $RANDOM $RANDOM $i; root=$((i+1)); fi
      printf -v sid '%016x' $((i+1)); printf -v par '%016x' $root
      pp=""; if ((i%6!=0)); then pp=',"parentSpanId":"'$par'"'; fi
      spans+=',{"traceId":"'$tid'","spanId":"'$sid'"'"$pp"',"name":"op'$((i%12))'","kind":2,"startTimeUnixNano":"'$((now-30000000))'","endTimeUnixNano":"'$now'","attributes":[{"key":"http.route","value":{"stringValue":"/r'$((i%20))'"}},{"key":"n","value":{"intValue":"'$i'"}}],"status":{"code":'$((RANDOM%10==0?2:1))'}}'
    done
    r2=$(post /v1/traces '{"resourceSpans":[{'"$RES"',"scopeSpans":[{"spans":['"${spans:1}"']}]}]}')
    pts=""
    for ((i=0;i<60;i++)); do pts+=',{"timeUnixNano":"'$now'","asDouble":'$((RANDOM%100))',"attributes":[{"key":"series","value":{"stringValue":"s'$i'"}}]}'; done
    r3=$(post /v1/metrics '{"resourceMetrics":[{'"$RES"',"scopeMetrics":[{"metrics":[{"name":"load.gauge","unit":"1","gauge":{"dataPoints":['"${pts:1}"']}}]}]}]}')
    for r in "$r1" "$r2" "$r3"; do case "$r" in *" 200 "*) ok=$((ok+1));; *) bad=$((bad+1)); echo "bad: $r";; esac; done
  fi
  batches=$((batches+1))
  while [ $SECONDS -eq $s ]; do sleep 0.05; done
done
echo "done batches=$batches ok=$ok bad=$bad"
"""

def machines():
    return ["m%d" % i for i in range(N)]

def start_sampler(c):
    incus("exec", c, "--", "sh", "-c", "cat > /tmp/samp.sh <<'EOS'\n" + SAMP + "EOS\n")
    incus("exec", c, "--", "sh", "-c", "kill $(cat /tmp/samp.pid 2>/dev/null) 2>/dev/null; nohup sh /tmp/samp.sh /tmp/samp.log >/dev/null 2>&1 & echo $! > /tmp/samp.pid")

def stop_sampler(c):
    """Stops the sampler and summarises: peaks in MiB, CPU as average cores and the busiest 5 s window."""
    incus("exec", c, "--", "sh", "-c", "kill $(cat /tmp/samp.pid) 2>/dev/null; true")
    raw = incus("exec", c, "--", "cat", "/tmp/samp.log")["output"]
    rows = []
    for ln in raw.split("\n"):
        f = ln.split(" ")
        if len(f) == 7 and len([x for x in f[1:] if x.isdigit()]) == 6:
            rows.append([float(f[0])] + [int(x) for x in f[1:]])
    if len(rows) < 2:
        return {"n": len(rows)}
    mib = 1024.0 * 1024.0
    out = {"n": len(rows), "secs": rows[-1][0] - rows[0][0]}
    out["cur_max"] = max([r[1] for r in rows]) / mib
    out["anon_max"] = max([r[2] for r in rows]) / mib
    out["file_max"] = max([r[3] for r in rows]) / mib
    out["rss_max"] = max([r[4] for r in rows]) / 1024.0
    out["hwm"] = max([r[5] for r in rows]) / 1024.0
    out["cur_end"] = rows[-1][1] / mib
    out["anon_end"] = rows[-1][2] / mib
    out["cpu_avg"] = (rows[-1][6] - rows[0][6]) / 1e6 / max(out["secs"], 1.0)
    peak = 0.0
    for i in range(5, len(rows)):
        w = rows[i][0] - rows[i - 5][0]
        if w > 0:
            peak = max(peak, (rows[i][6] - rows[i - 5][6]) / 1e6 / w)
    out["cpu_peak5"] = peak
    return out

def r1(x):
    return str(int(x * 10 + 0.5) / 10.0)

def r2(x):
    return str(int(x * 100 + 0.5) / 100.0)

def fmt(s):
    if s.get("n", 0) < 2:
        return "no samples"
    return "n=%d cgroup cur max %d MiB (anon %d, file %d) end %d/%d; program RSS max %d MiB, HWM %d; cpu avg %s peak5 %s cores" % (
        s["n"], int(s["cur_max"]), int(s["anon_max"]), int(s["file_max"]), int(s["cur_end"]), int(s["anon_end"]), int(s["rss_max"]), int(s["hwm"]), r2(s["cpu_avg"]), r2(s["cpu_peak5"]))

def mem_events(c):
    return incus("exec", c, "--", "sh", "-c", "cat /sys/fs/cgroup/memory.events; cat /sys/fs/cgroup/memory.max; cat /sys/fs/cgroup/cpu.max")["output"].replace("\n", " | ")

def run_load(e, ms, secs, pct = 100):
    for m in ms:
        guest_exec(e, m, "nohup bash /root/load.sh %d %d 1 %d %d > /root/load.out 2>&1 < /dev/null & echo started" % (secs, 4 * pct, 10 * pct, 8 * pct))

def load_wait(e, ms, secs):
    sleep(secs)
    outs = {}
    for m in ms:
        def done():
            r = guest_exec(e, m, "pgrep -f '[l]oad.sh' >/dev/null && echo running || cat /root/load.out", check = False)["output"]
            assert_true("running" not in r and "done" in r, "load still runs on %s" % m)
            return r
        outs[m] = retry(done, timeout = 180, every = 2).strip()
    return outs

def reads(e, ms):
    """The heaviest reads the tabs and tools make: a search that finds nothing (the whole store, short pages), a frequent term, traces
    (the ORDER BY over spans), one trace, metrics and a range of a metric."""
    t0 = now()
    pages = 0
    errs = []
    for m in ms:
        for order in ["desc", "asc"]:
            page = ""
            for _ in range(20):
                r = api_request("GET", logs_base(e, m) + "?q=zzqqnomatch&limit=100&order=" + order + page)
                if r["status"] != 200:
                    errs.append("search %s %d" % (m, r["status"]))
                    break
                pages += 1
                md = r["json"]["metadata"]
                if not md.get("next"):
                    break
                page = "&page=" + md["next"]
        r = api_request("GET", logs_base(e, m) + "?q=load&limit=1000&order=desc")
        if r["status"] != 200:
            errs.append("frequent term %s %d" % (m, r["status"]))
    t1 = now()
    base = "/environments/%s/machines/%%s/telemetry" % e
    tr = 0
    for m in ms:
        b = base % m
        for q in ["/traces?limit=500", "/traces?errors=true&limit=500", "/traces?limit=500&min_duration=1ms", "/metrics", "/metrics/range?name=load.gauge"]:
            r = api_request("GET", b + q)
            if r["status"] != 200:
                errs.append("%s%s %d" % (m, q, r["status"]))
            elif m == "m0":
                log("  read m0%s: %d bytes" % (q, len(r["body"])))
            elif q.startswith("/traces?limit=500") and tr == 0 and r["json"]["metadata"].get("traces"):
                tid = r["json"]["metadata"]["traces"][0]["trace_id"]
                r2 = api_request("GET", b + "/traces/" + tid)
                tr += 1
    t2 = now()
    return "search %d pages %ss, telemetry reads %ss, errors %s" % (pages, r1(t1 - t0), r1(t2 - t1), errs[:6])

# ---------------------------------------------------------------------------------------------------------------------------------

env = env_put([machine(m) for m in machines()] + [machine("m5")])
e = env["name"]
up(e)
store_on(e)
c = store_container(e)
log("container %s: %s" % (c, mem_events(c)))

for m in machines() + ["m5"]:
    guest_exec(e, m, "mkdir -p /etc/systemd/journald.conf.d && printf '[Journal]\\nRateLimitIntervalSec=0\\nRateLimitBurst=0\\n' > /etc/systemd/journald.conf.d/z.conf && systemctl restart systemd-journald")
    guest_exec(e, m, "cat > /root/load.sh <<'EOS'\n" + LOAD + "EOS\n")
    logs_set(e, m, True)
    wait_state(e, m, "following")
    r = api_request("PUT", "/environments/%s/machines/%s/telemetry/settings" % (e, m), body = {"enabled": True})
    assert_eq(r["status"], 200, r["body"])

def configure(cap, buf, cpu):
    r = api_request("PUT", ppath(e, NAME, "/settings"), body = {"config": {"memory-mib": str(cap)}})
    assert_eq(r["status"], 200, r["body"])
    pwait(e, NAME, "running")
    c = store_container(e)
    if cpu != "":
        incus("config", "set", c, "limits.cpu.allowance=" + cpu)
    else:
        incus("config", "unset", c, "limits.cpu.allowance", check = False)
    return c

def sinks():
    r = api_request("GET", "/environments/%s/machines/m0/telemetry/status" % e)
    out = []
    for sk in r["json"]["metadata"].get("sinks", []):
        out.append("%s sent=%s retries=%s failed=%s" % (sk.get("signal"), sk.get("sent"), sk.get("retries"), sk.get("failed")))
    return "; ".join(out)

def marker(c, why, wait = 300):
    t = now()
    guest_exec(e, "m0", "echo 'marker-%d' | systemd-cat -t marker" % int(t))
    def seen():
        assert_true(len(logs_all(e, "m0", "&q=marker-%d" % int(t))) >= 1, "marker not there")
    r = attempt(lambda: retry(seen, timeout = wait, every = 2))
    if r["ok"]:
        log("  marker (%s) readable after %ss" % (why, r1(now() - t)))
    else:
        log("  marker (%s) NOT readable after %ss: %s" % (why, r1(now() - t), r["error"][:120]))

def phase(c, label, ms, secs, pct):
    start_sampler(c)
    run_load(e, ms, secs, pct)
    outs = load_wait(e, ms, secs)
    log("%s %d machines: %s" % (label, len(ms), fmt(stop_sampler(c))))
    return outs

for (name, cap, buf, cpu, nm, build, numbering, kind) in PLAN:
    log("=== %s" % name)
    c = configure(cap, buf, cpu)
    ms = machines()[:nm]
    start_sampler(c)
    sleep(10)
    log("REST   %s" % fmt(stop_sampler(c)))
    if build:
        outs = phase(c, "BUILD (240 s at the caps)", machines(), BUILD_SECS, 100)
    if kind == "build":
        continue
    if kind == "cpu":
        phase(c, "TYPICAL 10 percent", ms, 40, 10)
        marker(c, "typical")
        phase(c, "MEDIUM 30 percent", ms, 40, 30)
        marker(c, "medium")
        phase(c, "CAPS 100 percent", ms, 60, 100)
        marker(c, "caps", 420)
        log("  sinks m0: %s" % sinks())
        log("EVENTS %s" % mem_events(c))
        continue
    if numbering:
        guest_exec(e, "m5", "nohup sh -c 'for i in $(seq 0 239); do echo \"num $i\" | systemd-cat -t num; sleep 1; done' >/dev/null 2>&1 </dev/null & echo started")
    numstart = now()
    outs = phase(c, "INGEST at the caps", ms, RUN_SECS, 100)
    log("  generator: %s" % outs["m0"])
    marker(c, "after the 60 s at the caps")
    log("  sinks m0: %s" % sinks())
    start_sampler(c)
    sleep(20)
    log("IDLE after ingest: %s" % fmt(stop_sampler(c)))
    start_sampler(c)
    msg = reads(e, ms)
    log("READS  %s: %s" % (msg, fmt(stop_sampler(c))))
    start_sampler(c)
    run_load(e, ms, RUN_SECS)
    msg = reads(e, ms)
    outs = load_wait(e, ms, 1)
    log("READS+INGEST %s: %s" % (msg, fmt(stop_sampler(c))))
    log("  generator: %s" % outs["m0"])
    if numbering:
        sleep(max(0, 245 - (now() - numstart)))
        log("  plugin state before the check of the numbered lines: %s" % attempt(lambda: pwait(e, NAME, "running", 600)))
        recs = retry(lambda: logs_all(e, "m5", "&q=num"), timeout = 900, every = 5)
        got = numbered(recs, "num")
        log("NUMBERED %d of 240, each once and in order: %s; gaps: %d" % (len(got), got == list(range(240)), len([r for r in recs if r["kind"] == "gap"])))
        drain0 = now()
        for _ in range(30):
            if got == list(range(240)):
                break
            sleep(20)
            recs = attempt(lambda: logs_all(e, "m5", "&q=num"))
            if recs["ok"]:
                got = numbered(recs["value"], "num")
        log("NUMBERED after waiting %ss more: %d of 240, each once and in order: %s" % (r1(now() - drain0), len(got), got == list(range(240))))
    for m in ["m0", "m5"]:
        log("LOG STATUS %s: %s" % (m, attempt(lambda: logs_status(e, m))))
    log("PROGRAM LOG %s" % attempt(lambda: incus("exec", c, "--", "sh", "-c", "journalctl --no-pager 2>/dev/null | grep 'memory: the container' | tail -2")["output"]))
    log("DISK   %s" % incus("exec", c, "--", "sh", "-c", "du -sm /var/lib/wei-plugin/data/store | cut -f1")["output"].strip())
    log("EVENTS %s" % mem_events(c))

destroy(e)
