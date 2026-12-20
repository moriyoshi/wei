// logprobe talks to the store program over its socket the way the daemon does, for the tests of the package
// (packaging/logd/test-*.sh). It is a test tool and is not shipped.
//
//	logprobe -socket PATH status
//	logprobe -socket PATH append MACHINE N     append N records "line i of MACHINE"
//	logprobe -socket PATH count MACHINE        records of the machine (a query of up to 1000)
//	logprobe -socket PATH usage
//	logprobe -socket PATH delete MACHINE
//	logprobe -socket PATH problems
//	logprobe -auto -socket PATH ...            the same calls through the store of logs.store: auto (what the daemon uses)
//	logprobe -auto -socket PATH watch SECONDS  one process that calls Usage every 100 ms and prints each change of the
//	                                           answer ("ok", or the error): the package installed or removed meanwhile
//
// Exit status 0: it worked; 1: the call was refused or failed (the message is printed); 3: the store is not running.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
)

func main() {
	sock := flag.String("socket", "/run/wei-logd/logd.sock", "the store's socket")
	auto := flag.Bool("auto", false, "use the store of logs.store: auto (looks for the socket at every call)")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: logprobe -socket PATH status|usage|problems|append M N|count M|delete M")
		os.Exit(2)
	}
	var c interface {
		logstore.Store
		Problems(context.Context) ([]remote.Problem, error)
		Status() remote.Status
	}
	if *auto {
		a := remote.NewAuto(*sock)
		defer a.Close()
		if len(args) > 0 && args[0] == "watch" {
			secs, _ := strconv.Atoi(args[1])
			watch(a, time.Duration(secs)*time.Second)
			return
		}
		c = autoOnly{a}
	} else {
		cl := remote.NewClient(*sock)
		defer cl.Close()
		c = cl
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	k := logstore.Key{Env: "probe"}
	if len(args) > 1 {
		k.Machine = args[1]
	}
	fail := func(err error) {
		fmt.Println("error:", err)
		if errors.Is(err, logstore.ErrUnavailable) {
			os.Exit(3)
		}
		os.Exit(1)
	}
	switch args[0] {
	case "status":
		if _, err := c.Usage(ctx); err != nil {
			fail(err)
		}
		s := c.Status()
		fmt.Printf("up=%v server=%q\n", s.Up, s.Server.Store)
	case "usage":
		u, err := c.Usage(ctx)
		if err != nil {
			fail(err)
		}
		fmt.Printf("records=%d bytes=%d limit=%d\n", u.Records, u.Bytes, u.LimitBytes)
	case "problems":
		p, err := c.Problems(ctx)
		if err != nil {
			fail(err)
		}
		for _, x := range p {
			fmt.Printf("%s: %s\n", x.Machine, x.What)
		}
		fmt.Printf("problems=%d\n", len(p))
	case "append":
		n, _ := strconv.Atoi(args[2])
		recs := make([]api.LogRecord, n)
		now := time.Now().UTC()
		for i := range recs {
			recs[i] = api.LogRecord{Kind: api.LogKindEntry, Time: now, ReceivedAt: now.Add(time.Duration(i) * time.Microsecond), Severity: api.LogInfo,
				Unit: "probe.service", Message: fmt.Sprintf("line %d of %s", i, k.Machine)}
		}
		kept, _, err := c.Append(ctx, k, recs, &logstore.Checkpoint{Cursor: "c" + args[2], Guest: "probe-id"})
		if err != nil {
			fail(err)
		}
		fmt.Printf("appended=%d\n", len(kept))
	case "count":
		p, err := c.Query(ctx, k, logstore.Query{Limit: 1000})
		if err != nil {
			fail(err)
		}
		fmt.Printf("records=%d\n", len(p.Records))
	case "delete":
		d, err := c.DeleteMachine(ctx, k)
		if err != nil {
			fail(err)
		}
		fmt.Printf("deleted=%d\n", d.Records)
	default:
		fmt.Fprintln(os.Stderr, "unknown command", args[0])
		os.Exit(2)
	}
}

// autoOnly lets the Auto store stand where the commands want a Client: status and problems are of the program
// itself and are not offered through it.
type autoOnly struct{ *remote.Auto }

func (autoOnly) Problems(context.Context) ([]remote.Problem, error) {
	return nil, errors.New("problems: not through -auto")
}
func (autoOnly) Status() remote.Status { return remote.Status{} }

// watch calls Usage every 100 ms for d and prints the answer whenever it changes.
func watch(a *remote.Auto, d time.Duration) {
	last := "\x00"
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := a.Usage(ctx)
		cancel()
		now := "ok"
		if err != nil {
			now = err.Error()
		}
		if now != last {
			fmt.Printf("%s %s\n", time.Now().Format("15:04:05.000"), now)
			last = now
		}
	}
}
