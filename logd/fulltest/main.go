// fulltest fills the disk under the store (run it with the directory on a small tmpfs) and checks what an
// append says, that what was acknowledged is there, and that the store goes on by itself when there is room.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/logd/imbhstore"
)

func main() {
	dir := os.Args[1]
	ballast := filepath.Join(dir, "ballast")
	ctx := context.Background()
	if err := os.WriteFile(ballast, make([]byte, 6<<20), 0o600); err != nil {
		panic(err)
	}
	st, err := imbhstore.Open(imbhstore.Options{Options: logstore.Options{MaxBytes: 1 << 30}, Dir: filepath.Join(dir, "store")})
	if err != nil {
		panic(err)
	}
	k := logstore.Key{Env: "e", Machine: "m"}
	msg := strings.Repeat("x", 600)
	acked := 0
	var firstErr error
	batch := func() error {
		now := time.Now().UTC()
		recs := make([]api.LogRecord, 100)
		for i := range recs {
			recs[i] = api.LogRecord{Kind: api.LogKindEntry, Time: now, ReceivedAt: now, Severity: api.LogInfo, Unit: "u", Message: fmt.Sprint(acked+i, " ", msg)}
		}
		_, _, err := st.Append(ctx, k, recs, &logstore.Checkpoint{Cursor: fmt.Sprint(acked + 100)})
		if err == nil {
			acked += 100
		}
		return err
	}
	for i := 0; i < 100000; i++ {
		if err := batch(); err != nil {
			firstErr = err
			break
		}
	}
	fmt.Printf("disk full after %d acknowledged records: %v\n", acked, firstErr)
	// the store answers while the disk is full
	p, err := st.Query(ctx, k, logstore.Query{Limit: 5, Desc: true})
	fmt.Printf("query while full: %d records, err=%v\n", len(p.Records), err)
	u, _ := st.MachineUsage(ctx, k)
	fmt.Printf("usage: %d records (acknowledged %d)\n", u.Records, acked)
	cp, _, _ := st.Checkpoint(ctx, k)
	fmt.Printf("checkpoint: %s (last acknowledged %d)\n", cp.Cursor, acked)
	for i := 0; i < 3; i++ {
		fmt.Printf("append again while full: %v\n", batch())
	}
	// room again
	_ = os.Remove(ballast)
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o600); err == nil {
		os.Remove(filepath.Join(dir, "x"))
	}
	fmt.Println("room made (the ballast file is removed)")
	var okAt int
	for i := 0; i < 20; i++ {
		if err := batch(); err == nil {
			okAt = i + 1
			break
		} else {
			fmt.Printf("  try %d: %v\n", i+1, err)
			time.Sleep(200 * time.Millisecond)
		}
	}
	fmt.Printf("append works again at try %d; acknowledged %d\n", okAt, acked)
	u, _ = st.MachineUsage(ctx, k)
	cp, _, _ = st.Checkpoint(ctx, k)
	fmt.Printf("usage now: %d records, checkpoint %s\n", u.Records, cp.Cursor)
	fmt.Printf("problems: %+v\n", st.Problems())
	if err := st.Close(); err != nil {
		fmt.Println("close:", err)
	}
	st, err = imbhstore.Open(imbhstore.Options{Options: logstore.Options{MaxBytes: 1 << 30}, Dir: filepath.Join(dir, "store")})
	if err != nil {
		fmt.Println("reopen:", err)
		return
	}
	u, _ = st.MachineUsage(ctx, k)
	fmt.Printf("after a restart: %d records (acknowledged %d)\n", u.Records, acked)
	st.Close()
}
