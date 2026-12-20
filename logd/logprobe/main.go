// logprobe talks to the logs plugin's store endpoint over HTTP the way the daemon does, for tests by hand and the package's tests (it is a test tool and is
// not shipped).
//
//	logprobe -addr HOST:PORT status
//	logprobe -addr HOST:PORT append MACHINE N     append N records "line i of MACHINE"
//	logprobe -addr HOST:PORT count MACHINE        records of the machine (a query of up to 1000)
//	logprobe -addr HOST:PORT usage
//	logprobe -addr HOST:PORT delete MACHINE
//	logprobe -addr HOST:PORT problems
//
// Exit status 0: it worked; 1: the call was refused or failed (the message is printed); 3: the store is not running.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/remote"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9006", "the plugin's address")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: logprobe -addr HOST:PORT status|usage|problems|append M N|count M|delete M")
		os.Exit(2)
	}
	c := remote.NewClient(func(ctx context.Context, req remote.Request) (remote.Response, error) {
		b, _ := json.Marshal(req)
		hr, _ := http.NewRequestWithContext(ctx, "POST", "http://"+*addr+"/v1/store", bytes.NewReader(b))
		hr.Header.Set("Wei-Caller", "daemon")
		hr.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(hr)
		if err != nil {
			return remote.Response{}, fmt.Errorf("%w: %v", logstore.ErrUnavailable, err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			return remote.Response{}, fmt.Errorf("%w: %s", logstore.ErrUnavailable, out)
		}
		var r remote.Response
		return r, json.Unmarshal(out, &r)
	})
	defer c.Close()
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
	case "status", "usage":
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
