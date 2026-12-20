package mux

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// Many streams at once, with random sizes, early closes from either side and
// half-closes: nothing deadlocks, the bytes that arrive are the bytes that
// were sent, and the session is still sound at the end.
func TestChaos(t *testing.T) {
	cli, srv := pair(t, Config{Window: 32 << 10, MaxStreams: 16}, Config{Window: 32 << 10, MaxStreams: 16})
	go func() {
		for {
			st, target, err := srv.Accept(context.Background())
			if err != nil {
				return
			}
			go func() {
				switch target {
				case "echo":
					io.Copy(st, st)
					st.CloseWrite()
					st.Close()
				case "hangup": // reads a little, then closes
					io.CopyN(io.Discard, st, 1000)
					st.Close()
				case "sink":
					io.Copy(io.Discard, st)
					st.Close()
				}
			}()
		}
	}()
	targets := []string{"echo", "echo", "hangup", "sink"}
	var wg sync.WaitGroup
	for i := 0; i < 120; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(i)))
			target := targets[r.Intn(len(targets))]
			st, err := cli.Open(ctx5(t), target)
			if err != nil {
				t.Error(err)
				return
			}
			msg := make([]byte, r.Intn(200<<10))
			r.Read(msg)
			switch target {
			case "echo":
				go func() { st.Write(msg); st.CloseWrite() }()
				if r.Intn(5) == 0 { // read part, then leave
					io.CopyN(io.Discard, st, int64(len(msg)/2))
					st.Close()
					return
				}
				got, err := io.ReadAll(st)
				if err != nil || !bytes.Equal(got, msg) {
					t.Errorf("echo %d: %d of %d bytes, %v", i, len(got), len(msg), err)
				}
				st.Close()
			default:
				st.Write(msg) // may fail when the peer hangs up: fine
				st.CloseWrite()
				io.Copy(io.Discard, st)
				st.Close()
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		t.Fatal("deadlock: streams did not finish")
	}
	waitFor(t, func() bool { return cli.NumStreams() == 0 && srv.NumStreams() == 0 }, "all streams to be forgotten")
	select {
	case <-cli.Done():
		t.Fatalf("the session died: %v", cli.Err())
	case <-srv.Done():
		t.Fatalf("the session died: %v", srv.Err())
	default:
	}
}
