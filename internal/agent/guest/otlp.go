package guest

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/agent/otlp"
)

// OTLP/HTTP from the applications of the machine (target "otlp", see internal/agent/api/otlp.go). The
// receiver lives as long as the host's stream: when the host closes it (telemetry turned off, the
// session ended) the ports are closed.

// otlpStreams limits the receivers to one at a time: the port is one.
var otlpStreams atomic.Int32

// otlpDropsEvery is how often the drops and the figures are sent when they changed.
var otlpDropsEvery = 2 * time.Second

func serveOTLP(st *mux.Stream, addr string, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	if addr == "" {
		addr = otlp.Addr
	}
	br := bufio.NewReaderSize(st, 4<<10)
	line, err := readLogsLine(br)
	if err != nil {
		logf("otlp: reading the open request: %v", err)
		return
	}
	state := func(reason string) {
		b, _ := json.Marshal(api.OTLPState{State: "failing", Reason: reason})
		_ = api.WriteOTLPFrame(st, api.OTLPFrameState, 0, b)
		_ = st.CloseWrite()
		_ = st.SetReadDeadline(time.Now().Add(logsLinger))
		_, _ = io.Copy(io.Discard, br)
	}
	var open api.OTLPOpen
	if err := json.Unmarshal(line, &open); err != nil || open.V != api.OTLPProto {
		state("this agent does not speak that version of the OTLP protocol")
		return
	}
	if !otlpStreams.CompareAndSwap(0, 1) {
		state("a stream of OTLP is already open on this machine")
		return
	}
	defer otlpStreams.Store(0)
	lns, err := otlp.Listen(addr)
	if err != nil {
		state("can't listen for OTLP on " + addr + ": " + err.Error())
		return
	}
	rcv := otlp.New(otlp.Limits{MaxBody: open.MaxBody, QueueBytes: open.QueueBytes, QueueItems: open.QueueItems,
		BytesRate: float64(open.BytesPerSecond), ReqRate: float64(open.ReqPerSecond)})
	srv := rcv.Server()
	// Shells of the machine point their exporters at it while it listens (only the real address: that is what the
	// script says).
	if addr == otlpProfileAddr {
		if err := otlpProfileOn(); err != nil {
			logf("otlp: the login script for the OpenTelemetry variables: %v", err)
		}
		defer otlpProfileOff()
	}
	var wg sync.WaitGroup
	hello := api.OTLPHello{}
	for _, ln := range lns {
		hello.Listen = append(hello.Listen, ln.Addr().String())
		wg.Add(1)
		go func() { defer wg.Done(); _ = srv.Serve(ln) }()
	}
	defer func() {
		_ = srv.Close()
		rcv.Close()
		wg.Wait()
	}()
	// the end of the host's side ends the receiver
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(io.Discard, br)
		rcv.Close()
	}()
	hb, _ := json.Marshal(hello)
	var wmu sync.Mutex
	write := func(typ, flags byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return api.WriteOTLPFrame(st, typ, flags, p)
	}
	if err := write(api.OTLPFrameHello, 0, hb); err != nil {
		return
	}
	// drops and figures, now and then
	stop := make(chan struct{})
	var dwg sync.WaitGroup
	dwg.Add(1)
	go func() {
		defer dwg.Done()
		var last api.OTLPDrops
		tick := time.NewTicker(otlpDropsEvery)
		defer tick.Stop()
		send := func() {
			d := rcv.Drops()
			n, b := rcv.Accepted()
			cur := api.OTLPDrops{Rate: d.Rate, Queue: d.Queue, Size: d.Size, Format: d.Format, Busy: d.Busy, Accepted: n, Bytes: b}
			delta := api.OTLPDrops{Rate: cur.Rate - last.Rate, Queue: cur.Queue - last.Queue, Size: cur.Size - last.Size,
				Format: cur.Format - last.Format, Busy: cur.Busy - last.Busy, Accepted: cur.Accepted - last.Accepted, Bytes: cur.Bytes - last.Bytes}
			if delta == (api.OTLPDrops{}) {
				return
			}
			last = cur
			p, _ := json.Marshal(delta)
			_ = write(api.OTLPFrameDrops, 0, p)
		}
		for {
			select {
			case <-stop:
				send()
				return
			case <-tick.C:
				send()
			}
		}
	}()
	defer func() { close(stop); dwg.Wait() }()
	for {
		it, ok := rcv.Next()
		if !ok {
			break
		}
		var flags byte
		if it.JSON {
			flags = api.OTLPFlagJSON
		}
		if err := write(it.Signal, flags, it.Body); err != nil {
			if !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, net.ErrClosed) {
				logf("otlp: %v", err)
			}
			break
		}
	}
	_ = st.CloseWrite()
	select {
	case <-ended:
	case <-time.After(logsLinger):
	}
}
