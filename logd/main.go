// wei-logd is the program of the plugin `logs`: IMBH, the embedded database that keeps the logs, traces and metrics of an environment's machines, behind the
// plugin's HTTP API (package logsplugin). The package wei installs it at /usr/libexec/wei/wei-logd; the daemon pushes it into the plugin's container
// (the box wei/logs-image) at every start, and the container runs it as the account wei-plugin. It is the one program of the product that uses glibc
// (2.35 or newer): the daemon stays a static file.
//
// It is started by the daemon with the plugin's environment (WEI_PLUGIN_LISTEN, WEI_PLUGIN_DATA, WEI_PLUGIN_ENV, WEI_SETTING_*); the flags are for the
// tests and for a person who runs it by hand.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/logsrv"
	"github.com/moriyoshi/wei/internal/logstore/remote"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
	"github.com/moriyoshi/wei/logd/imbhstore"
)

// limitArenas starts the program again with MALLOC_ARENA_MAX=2 if it is not set. glibc reads it when it starts, so
// it cannot be set from inside; without it every thread of IMBH's runtimes gets an arena of its own and a program
// with a few hundred databases used four times the memory (measured: 404 MB against 90 MB).
func limitArenas() {
	if os.Getenv("MALLOC_ARENA_MAX") != "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	_ = syscall.Exec(exe, os.Args, append(os.Environ(), "MALLOC_ARENA_MAX=2"))
}

// containerMemoryMiB is the memory limit of the container the program runs in, in MiB: the cgroup's, which Incus sets from the plugin's memory (and the setting
// memory-mib). 0 when there is none or it can't be read (the default container's is assumed then).
func containerMemoryMiB() uint64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil && n > 0 && n < 1<<50 { // "max", and cgroup v1's page-rounded "no limit", are not figures
			return n >> 20
		}
	}
	return 0
}

// version is set by the build (-X main.version=...): the version of the package.
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--selftest" {
		// What the daemon asks of a box image before it trusts it (imagecheck.Verify decides): the account, the init, the interfaces.
		if err := json.NewEncoder(os.Stdout).Encode(imagecheck.Run(logsrv.Name, nil)); err != nil {
			fmt.Fprintln(os.Stderr, "wei-logd:", err)
			os.Exit(1)
		}
		return
	}
	limitArenas()
	var (
		listenAddr = flag.String("listen", "", "the address to serve the plugin's API on (WEI_PLUGIN_LISTEN, or 127.0.0.1:9006)")
		dataDir    = flag.String("data", "", "the plugin's data folder (WEI_PLUGIN_DATA); the databases are in store/ in it")
		memBudget  = flag.Uint64("memory-mb", 0, "memory that all open databases may use for buffers and caches together, in MiB (0: a quarter of the container's memory)")
		maxOpen    = flag.Int("max-open", 0, "machines whose database is open at once (0: from the buffers, 4 to 16)")
		idleClose  = flag.Duration("idle-close", 15*time.Minute, "close a machine's database after this long without use")
		budget     = flag.Duration("search-budget", 5*time.Second, "how long a search reads before it answers with what it has and a Next (a short page)")
		retention  = flag.Duration("retention", 0, "how long records are kept (0: the setting retention_hours, 168 hours by default)")
		maxBytes   = flag.Int64("max-bytes", 0, "bytes of records kept (0: the setting max_mib, 512 MiB by default)")
	)
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("wei-logd %s (%s)\n", version, imbhstore.EngineVersion())
		return
	}
	log.SetFlags(0) // the journal has the time

	imagecheck.RaiseLoopback()
	addr := firstOf(*listenAddr, os.Getenv("WEI_PLUGIN_LISTEN"), "127.0.0.1:"+strconv.Itoa(logsrv.Port))
	data := firstOf(*dataDir, os.Getenv("WEI_PLUGIN_DATA"), logsrv.DataPath)
	settings := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "WEI_SETTING_") {
			settings[strings.ToLower(strings.TrimPrefix(k, "WEI_SETTING_"))] = v
		}
	}
	opts := logsrv.OptionsOf(settings)
	if *retention != 0 {
		opts.Retention = *retention
	}
	if *maxBytes != 0 {
		opts.MaxBytes = *maxBytes
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	// The listener is open (made by root, on the loopback); what comes next reads what guests sent, as the account wei-plugin.
	if err := dropPrivileges(data); err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join(data, "store")
	// A test hook: the file search-budget in the plugin's volume (a duration, "1ms") stands for --search-budget, which the daemon
	// cannot pass; the end-to-end scenario of short pages writes it. A volume is the plugin's own: only it and the person who
	// owns the environment can write there.
	if b, err := os.ReadFile(filepath.Join(data, "search-budget")); err == nil {
		if d, err := time.ParseDuration(strings.TrimSpace(string(b))); err == nil && d > 0 {
			*budget = d
		}
	}
	// The buffers are sized from the container's memory, so that the two cannot disagree (the flags are for a person who runs the program by hand).
	limit := containerMemoryMiB()
	if *memBudget == 0 {
		*memBudget = logsrv.BufferMiB(limit)
	}
	if *maxOpen == 0 {
		*maxOpen = logsrv.MaxOpenFor(*memBudget)
	}
	log.Printf("memory: the container has %d MiB, the buffers %d MiB, %d databases open at most", limit, *memBudget, *maxOpen)
	st, err := imbhstore.Open(imbhstore.Options{
		Options: logstore.Options{Retention: opts.Retention, MaxBytes: opts.MaxBytes},
		Dir:     dir, MemoryBudgetBytes: *memBudget << 20, MaxOpen: *maxOpen, IdleClose: *idleClose, QueryBudget: *budget,
		OnProblem: func(p imbhstore.Problem) { log.Printf("PROBLEM: %s: %s (set aside at %s)", p.Machine, p.What, p.Where) },
	})
	if err != nil {
		log.Fatalf("opening the store in %s: %v", dir, err)
	}
	h := &logsrv.Handler{Store: st, Log: log.New(os.Stderr, "", 0)}
	h.Problems = func() []remote.Problem {
		var out []remote.Problem
		for _, p := range st.Problems() {
			out = append(out, remote.Problem(p))
		}
		return out
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go background(ctx, st)
	log.Printf("serving %s, store in %s (%s)", addr, dir, imbhstore.EngineVersion())
	if err := logsrv.ServeHandler(ctx, ln, h); err != nil {
		log.Printf("serve: %v", err)
	}
	log.Printf("stopping")
	if err := st.Close(); err != nil {
		log.Printf("closing the store: %v", err)
		os.Exit(1)
	}
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// background keeps the databases' own retention going once a day, and answers the watchdog of systemd:
// a process that cannot answer a Usage call is wedged, and is restarted.
func background(ctx context.Context, st *imbhstore.Store) {
	wd := time.Duration(0)
	if us, err := strconv.ParseInt(os.Getenv("WATCHDOG_USEC"), 10, 64); err == nil && us > 0 {
		wd = time.Duration(us) * time.Microsecond / 2
	}
	tick := time.NewTicker(max(wd, time.Hour))
	if wd > 0 {
		tick.Reset(wd)
	}
	defer tick.Stop()
	day := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c, cancel := context.WithTimeout(ctx, wd)
		if wd > 0 {
			if _, err := st.Usage(c); err == nil {
				notify("WATCHDOG=1")
			}
		}
		cancel()
		if time.Since(day) > time.Hour { // every hour: this is what makes IMBH drop the segments of machines that nobody writes to
			day = time.Now()
			if err := st.Maintain(ctx); err != nil {
				log.Printf("maintenance: %v", err)
			}
		}
	}
}

// notify tells systemd (sd_notify).
func notify(state string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}
	c, err := net.Dial("unixgram", path)
	if err != nil {
		return
	}
	defer c.Close()
	fmt.Fprint(c, state)
}
