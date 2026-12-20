// wei-logd keeps the logs of machines in IMBH and serves them to the daemon over a Unix socket
// (package remote). It is a program of its own, linked through bao: it is the one place in the product that
// uses glibc (2.35 or newer), and the daemon stays a static file. Run it from a systemd unit
// (packaging/wei-logd.service).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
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

// version is set by the build (-X main.version=...): the version of the package.
var version = "dev"

func main() {
	limitArenas()
	var (
		sockPath  = flag.String("socket", "/run/wei-logd/logd.sock", "the socket to serve on (a directory of its own)")
		dir       = flag.String("dir", "/var/lib/wei-logd", "where the databases are")
		retention = flag.Duration("retention", 0, "how long records are kept (0: 7 days)")
		maxBytes  = flag.Int64("max-bytes", 0, "bytes of records kept (0: 512 MiB)")
		memBudget = flag.Uint64("memory-mb", 256, "memory that all open databases may use for buffers and caches together, in MiB")
		maxOpen   = flag.Int("max-open", 16, "machines whose database is open at once")
		idleClose = flag.Duration("idle-close", 15*time.Minute, "close a machine's database after this long without use")
		budget    = flag.Duration("search-budget", 5*time.Second, "how long a search reads before it answers with what it has and a Next (a short page)")
		allowUID  = flag.Int("allow-uid", 0, "the one user that may connect (the daemon's)")
	)
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("wei-logd %s (%s)\n", version, imbhstore.EngineVersion())
		return
	}
	log.SetFlags(0) // the journal has the time

	st, err := imbhstore.Open(imbhstore.Options{
		Options: logstore.Options{Retention: *retention, MaxBytes: *maxBytes},
		Dir:     *dir, MemoryBudgetBytes: *memBudget << 20, MaxOpen: *maxOpen, IdleClose: *idleClose, QueryBudget: *budget,
		OnProblem: func(p imbhstore.Problem) { log.Printf("PROBLEM: %s: %s (set aside at %s)", p.Machine, p.What, p.Where) },
	})
	if err != nil {
		log.Fatalf("opening the store in %s: %v", *dir, err)
	}
	srv := &remote.Server{Store: st, Info: imbhstore.EngineVersion(), Logf: log.Printf, AllowUID: []uint32{uint32(*allowUID)}}
	srv.Problems = func() []remote.Problem {
		var out []remote.Problem
		for _, p := range st.Problems() {
			out = append(out, remote.Problem(p))
		}
		return out
	}
	ln, err := listen(*sockPath)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		<-ctx.Done()
		log.Printf("stopping")
		_ = srv.Close()
	}()
	go background(ctx, st)
	notify("READY=1")
	log.Printf("serving %s, store in %s (%s)", *sockPath, *dir, imbhstore.EngineVersion())
	if err := srv.Serve(ln); err != nil {
		log.Printf("serve: %v", err)
	}
	if err := st.Close(); err != nil {
		log.Printf("closing the store: %v", err)
		os.Exit(1)
	}
}

func listen(path string) (net.Listener, error) {
	if os.Getenv("LISTEN_FDS") == "1" && os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) { // socket activation
		return net.FileListener(os.NewFile(3, "socket"))
	}
	_ = os.Remove(path)
	old := syscall.Umask(0o117)
	defer syscall.Umask(old)
	return net.Listen("unix", path)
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
