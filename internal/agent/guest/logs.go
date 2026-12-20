package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/journal"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The machine's journal on the host's session (target "logs", see
// internal/agent/api/logs.go): one follower of the journal for each stream, with
// the stream's own window so that it can't hold up the terminals and the screens
// on the same session. Nothing is buffered here beyond one line: the host
// acknowledges what it has stored, and the agent stops reading the journal
// when the unacknowledged bytes reach the window (the journal is the buffer).

// logsStreams limits the followers to one at a time: a second stream of the
// same session would read the same journal twice.
var logsStreams atomic.Int32

// serveLogs serves one logs stream until the host closes it. run is the
// journal's runner (nil: the system's).
func serveLogs(st *mux.Stream, run journal.Runner, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	// The open request is read before anything is refused: a stream closed with the host's
	// request still unread is reset, and the refusal, which is the reason, is lost with it.
	br := bufio.NewReaderSize(st, 64<<10)
	line, err := readLogsLine(br)
	if err != nil {
		logf("logs: reading the open request: %v", err)
		return
	}
	if !logsStreams.CompareAndSwap(0, 1) {
		writeLogsLine(st, agentapi.LogsMsg{T: agentapi.LogsState, State: string(api.LogsFailing), Reason: "a stream of logs is already open on this session"})
		lingerLogs(st, br)
		return
	}
	defer logsStreams.Store(0)
	if run == nil {
		run = &journal.ExecRunner{}
	}
	var open agentapi.LogsOpen
	if err := json.Unmarshal(line, &open); err != nil || open.V != agentapi.LogsProto {
		writeLogsLine(st, agentapi.LogsMsg{T: agentapi.LogsState, State: string(api.LogsFailing), Reason: "this agent does not speak that version of the logs protocol"})
		lingerLogs(st, br)
		return
	}
	window := int64(open.Window)
	if window <= 0 {
		window = agentapi.DefaultLogsWindow
	}
	window = min(window, agentapi.MaxLogsWindow)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var (
		mu    sync.Mutex
		cond  = sync.NewCond(&mu)
		sent  int64
		acked int64
	)
	// The acknowledgements: the end of the stream ends the follower.
	ackDone := make(chan struct{})
	go func() {
		defer close(ackDone)
		defer cancel()
		defer func() { mu.Lock(); cond.Broadcast(); mu.Unlock() }()
		for {
			line, err := readLogsLine(br)
			if err != nil {
				return
			}
			var a agentapi.LogsAck
			if json.Unmarshal(line, &a) != nil {
				continue
			}
			mu.Lock()
			if a.Ack > acked && a.Ack <= sent {
				acked = a.Ack
			}
			cond.Broadcast()
			mu.Unlock()
		}
	}()
	go func() {
		<-ctx.Done()
		mu.Lock()
		cond.Broadcast()
		mu.Unlock()
	}()

	send := func(m agentapi.LogsMsg) error {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		if len(b) > agentapi.MaxLogsLine {
			// Not possible within the limits; refuse rather than send what the
			// host would refuse.
			return errors.New("a record larger than the line limit")
		}
		mu.Lock()
		for sent-acked >= window && ctx.Err() == nil {
			cond.Wait()
		}
		if ctx.Err() != nil {
			mu.Unlock()
			return ctx.Err()
		}
		sent += int64(len(b))
		mu.Unlock()
		_, err = st.Write(b)
		return err
	}
	err = journal.New(journal.Config{Runner: run}).Run(ctx, open, send)
	if err != nil && ctx.Err() == nil {
		logf("logs: %v", err)
	}
	// What was sent last (a reason, the end of a journal) is read by the host before it hears of
	// the end: Close of a stream is a reset, and a reset can overtake the data before it.
	_ = st.CloseWrite()
	select {
	case <-ackDone:
	case <-time.After(logsLinger):
	}
}

// logsLinger is how long a stream that has said its last word waits for the host to close it.
const logsLinger = 2 * time.Second

// lingerLogs ends a stream that was refused: the answer is finished, then the host's end is awaited, so that
// the answer is read before the close reaches the host as a reset.
func lingerLogs(st *mux.Stream, br *bufio.Reader) {
	_ = st.CloseWrite()
	_ = st.SetReadDeadline(time.Now().Add(logsLinger))
	_, _ = io.Copy(io.Discard, br)
}

func writeLogsLine(w io.Writer, m agentapi.LogsMsg) {
	b, _ := json.Marshal(m)
	_, _ = w.Write(append(b, '\n'))
}

// readLogsLine reads one line of at most MaxLogsLine bytes.
func readLogsLine(br *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		chunk, err := br.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > agentapi.MaxLogsLine {
			return nil, errors.New("a line over the limit")
		}
		if err == nil {
			return out, nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}
