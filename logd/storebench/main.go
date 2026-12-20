// storebench drives the IMBH store like the daemon would: machines that write lines at a rate, a store with
// limits, and a sampler that reads the disk use (du of the whole directory) and the store's own counts.
package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/logd/imbhstore"
)

func status(key string) string {
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, key+":") {
			return strings.TrimSpace(strings.TrimPrefix(l, key+":"))
		}
	}
	return "?"
}

func fds() int {
	e, _ := os.ReadDir("/proc/self/fd")
	return len(e)
}

func du(dir string) int64 {
	var n int64
	_ = filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

func main() {
	dir := flag.String("dir", "", "directory of the store, emptied first (default: a new temporary one, removed at the end)")
	machines := flag.Int("machines", 4, "machines")
	rate := flag.Int("rate", 1000, "lines per second, all machines together")
	secs := flag.Int("secs", 300, "seconds")
	maxMB := flag.Int64("max-mb", 32, "limit of the store in MiB (the product has 512)")
	retention := flag.Duration("retention", 7*24*time.Hour, "retention")
	sealBuf := flag.Int64("seal-buffer", 0, "seal at this many buffered bytes")
	sealWAL := flag.Int64("seal-wal", 0, "seal at this many bytes of log")
	sealEvery := flag.Duration("seal-every", 0, "seal at least this often")
	janitor := flag.Duration("janitor", 0, "janitor every")
	noisy := flag.Float64("noisy", 0, "share of the lines that the first machine writes (0: equal)")
	sample := flag.Duration("sample", 10*time.Second, "sample every")
	idle := flag.Duration("idle-close", 0, "idle close")
	maxOpen := flag.Int("max-open", 0, "databases open at once")
	memMB := flag.Uint64("memory-mb", 0, "memory budget of all databases, MiB")
	flag.Parse()
	if *dir == "" {
		d, err := os.MkdirTemp("", "storebench-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer os.RemoveAll(d)
		*dir = d
	}
	_ = os.RemoveAll(*dir)
	st, err := imbhstore.Open(imbhstore.Options{Options: logstore.Options{Retention: *retention, MaxBytes: *maxMB << 20}, Dir: *dir, SealBufferBytes: *sealBuf, SealWALBytes: *sealWAL, SealEvery: *sealEvery, JanitorEvery: *janitor, IdleClose: *idle, MaxOpen: *maxOpen, MemoryBudgetBytes: *memMB << 20,
		OnProblem: func(p imbhstore.Problem) { fmt.Println("PROBLEM", p) }})
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	start := time.Now()
	lines := make([]int64, *machines)
	var lmu sync.Mutex
	var worst time.Duration
	var all []time.Duration
	for i := 0; i < *machines; i++ {
		share := float64(1) / float64(*machines)
		if *noisy > 0 {
			if i == 0 {
				share = *noisy
			} else if *machines > 1 {
				share = (1 - *noisy) / float64(*machines-1)
			}
		}
		perSec := float64(*rate) * share
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k := logstore.Key{Env: "env", Machine: fmt.Sprintf("m%03d", i)}
			t := time.NewTicker(time.Second)
			defer t.Stop()
			carry := 0.0
			n := 0
			for {
				select {
				case <-stop:
					return
				case <-t.C:
				}
				carry += perSec
				c := int(carry)
				carry -= float64(c)
				if c == 0 {
					continue
				}
				recs := make([]api.LogRecord, c)
				now := time.Now().UTC()
				step := time.Duration(float64(time.Second) / max(perSec, 1)) // lines have times of their own, as in life
				for j := range recs {
					n++
					at := now.Add(-time.Duration(len(recs)-1-j) * step)
					recs[j] = api.LogRecord{Kind: api.LogKindEntry, Time: at, ReceivedAt: at, Severity: api.LogInfo, Unit: "app.service",
						Message: fmt.Sprintf("request %d from 10.0.%d.%d handled in %d ms status=200 path=/api/v1/items/%d", n, rand.Intn(255), rand.Intn(255), rand.Intn(900), rand.Intn(100000))}
				}
				t0 := time.Now()
				if _, _, err := st.Append(ctx, k, recs, &logstore.Checkpoint{Cursor: fmt.Sprint(n), Guest: "g"}); err != nil {
					fmt.Println("append:", err)
					continue
				}
				d := time.Since(t0)
				lmu.Lock()
				lines[i] += int64(c)
				worst = max(worst, d)
				all = append(all, d)
				if d > time.Second {
					fmt.Printf("  slow append: machine %d, %d lines, %v, at %.1fs\n", i, c, d.Round(time.Millisecond), time.Since(start).Seconds())
				}
				lmu.Unlock()
			}
		}(i)
	}
	fmt.Printf("%d machines, %d lines/s, limit %d MiB, retention %v\n", *machines, *rate, *maxMB, *retention)
	fmt.Printf("%6s %9s %10s %10s %10s %8s %6s %5s %s\n", "t(s)", "lines", "logical", "disk", "disk/lim", "RSS", "thr", "fds", "worst append")
	tick := time.NewTicker(*sample)
	defer tick.Stop()
	maxDisk := int64(0)
	for time.Since(start) < time.Duration(*secs)*time.Second {
		<-tick.C
		u, _ := st.Usage(ctx)
		d := du(*dir)
		maxDisk = max(maxDisk, d)
		var total int64
		lmu.Lock()
		for _, n := range lines {
			total += n
		}
		w := worst
		worst = 0
		lmu.Unlock()
		qk := logstore.Key{Env: "env", Machine: "m000"}
		q0 := time.Now()
		pg, qerr := st.Query(ctx, qk, logstore.Query{Limit: 100, Desc: true})
		qd := time.Since(q0).Round(time.Millisecond)
		q0 = time.Now()
		pg2, qerr2 := st.Query(ctx, qk, logstore.Query{Limit: 100, Filter: logstore.Filter{Text: "path=/api/v1/items/777"}})
		qd2 := time.Since(q0).Round(time.Millisecond)
		fmt.Printf("       query last 100: %d records in %v err=%v; text search: %d in %v err=%v\n", len(pg.Records), qd, qerr, len(pg2.Records), qd2, qerr2)
		fmt.Printf("%6.0f %9d %7.1f MiB %7.1f MiB %9.2f %8s %6s %5d %v\n", time.Since(start).Seconds(), total, float64(u.Bytes)/(1<<20), float64(d)/(1<<20), float64(d)/float64(*maxMB<<20), status("VmRSS"), status("Threads"), fds(), w.Round(time.Millisecond))
	}
	close(stop)
	wg.Wait()
	lmu.Lock()
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	if n := len(all); n > 0 {
		fmt.Printf("append latency over %d appends: p50 %v, p90 %v, p99 %v, max %v\n", n, all[n/2].Round(time.Microsecond), all[n*9/10].Round(time.Microsecond), all[n*99/100].Round(time.Microsecond), all[n-1].Round(time.Microsecond))
	}
	lmu.Unlock()
	for i := 0; i < *machines; i++ {
		mu, _ := st.MachineUsage(ctx, logstore.Key{Env: "env", Machine: fmt.Sprintf("m%03d", i)})
		fmt.Printf("machine %d: wrote %d lines, kept %d records, %.1f MiB logical\n", i, lines[i], mu.Records, float64(mu.Bytes)/(1<<20))
	}
	u, _ := st.Usage(ctx)
	fmt.Printf("store: %d records, %.1f MiB logical of %d MiB; disk now %.1f MiB, at most %.1f MiB\n", u.Records, float64(u.Bytes)/(1<<20), *maxMB, float64(du(*dir))/(1<<20), float64(maxDisk)/(1<<20))
	t0 := time.Now()
	_ = st.Close()
	fmt.Printf("close: %v; disk %.1f MiB\n", time.Since(t0).Round(time.Millisecond), float64(du(*dir))/(1<<20))
	t0 = time.Now()
	st2, err := imbhstore.Open(imbhstore.Options{Options: logstore.Options{Retention: *retention, MaxBytes: *maxMB << 20}, Dir: *dir, IdleClose: *idle, MaxOpen: *maxOpen})
	if err != nil {
		panic(err)
	}
	u2, _ := st2.Usage(ctx)
	fmt.Printf("start again with %d machines, %d records: %v; RSS %s, threads %s, fds %d\n", *machines, u2.Records, time.Since(t0).Round(time.Millisecond), status("VmRSS"), status("Threads"), fds())
	_ = st2.Close()
}
