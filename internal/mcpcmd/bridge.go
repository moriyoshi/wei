package mcpcmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/client"
)

// Limits of the bridge.
const (
	// maxMessage is the longest message accepted from the client; the daemon
	// refuses more than 1 MiB anyway.
	maxMessage = 2 << 20
	// maxInFlight bounds the calls made at once.
	maxInFlight = 64
)

// retryDial is how often and for how long a message is retried while the
// daemon isn't there: a restart takes a few seconds.
var (
	dialRetryEvery = time.Second
	dialRetryFor   = 20 * time.Second
)

// Bridge carries MCP over stdio to the daemon: each message the client writes
// is posted to the daemon's /mcp endpoint on its Unix socket, and what comes
// back is written as one line. The tools, the sessions and the checks are all
// in the daemon, so the bridge keeps nothing between messages and a daemon that
// restarts is found again by the next message.
//
// out carries nothing but protocol: one JSON-RPC message per line. Anything
// else the bridge has to say goes to logw.
type Bridge struct {
	C    *client.Client
	In   io.Reader
	Out  io.Writer
	Logw io.Writer

	wmu sync.Mutex // serialises writes to Out

	mu       sync.Mutex
	inflight map[string]context.CancelFunc // request id (raw JSON) -> cancel
	version  string                        // protocol version negotiated by initialize
}

// Run serves until In ends or ctx is cancelled. It returns when everything in
// flight has been answered or abandoned.
func (b *Bridge) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.inflight = map[string]context.CancelFunc{}
	sem := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup

	r := bufio.NewReaderSize(b.In, 64<<10)
	for {
		line, err := readLine(r)
		if len(bytes.TrimSpace(line)) > 0 {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				err = ctx.Err()
			}
			if err == nil || errors.Is(err, io.EOF) {
				wg.Add(1)
				go func(msg []byte) {
					defer wg.Done()
					defer func() { <-sem }()
					b.handle(ctx, msg)
				}(line)
			}
		}
		if err != nil {
			// stdin closed (or a message was too long to read on): the client
			// is gone. What is still waiting for the daemon has no reader.
			if errors.Is(err, errTooLong) {
				b.reply(nil, -32600, "the message is too long")
				continue
			}
			cancel()
			wg.Wait()
			if errors.Is(err, io.EOF) || errors.Is(err, ctx.Err()) {
				return nil
			}
			return err
		}
	}
}

var errTooLong = errors.New("line too long")

// readLine reads up to a newline. A line longer than maxMessage is skipped
// to its end and reported as errTooLong.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) <= maxMessage {
			line = append(line, chunk...)
		}
		switch {
		case err == nil:
			if len(line) > maxMessage {
				return nil, errTooLong
			}
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			if len(line) >= maxMessage {
				// Drop the rest of this line.
				for {
					_, e := r.ReadSlice('\n')
					if e == nil {
						return nil, errTooLong
					}
					if !errors.Is(e, bufio.ErrBufferFull) {
						return nil, e
					}
				}
			}
		default:
			return line, err
		}
	}
}

type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name      string          `json:"name"`
		RequestID json.RawMessage `json:"requestId"`
		Meta      map[string]any  `json:"_meta"`
	} `json:"params"`
}

func (b *Bridge) handle(ctx context.Context, msg []byte) {
	msg = bytes.TrimSpace(msg)
	if msg[0] == '[' {
		b.reply(nil, -32600, "batches are not supported")
		return
	}
	var env envelope
	if err := json.Unmarshal(msg, &env); err != nil || env.Method == "" {
		// A response from the client, or noise: the server asks for nothing,
		// so nothing can be a response to it.
		if err != nil {
			b.reply(nil, -32700, "the message is not valid JSON")
		}
		return
	}
	hasID := len(env.ID) > 0 && string(env.ID) != "null"

	// A cancellation (older protocol versions) reaches the call in flight.
	if env.Method == "notifications/cancelled" {
		b.mu.Lock()
		cancel := b.inflight[string(env.Params.RequestID)]
		b.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}

	hdr := http.Header{}
	hdr.Set("Mcp-Method", env.Method)
	if env.Params.Name != "" && (env.Method == "tools/call" || env.Method == "prompts/get") {
		hdr.Set("Mcp-Name", env.Params.Name)
	}
	if v, ok := env.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string); ok {
		hdr.Set("MCP-Protocol-Version", v)
	} else if env.Method != "initialize" {
		b.mu.Lock()
		v := b.version
		b.mu.Unlock()
		if v != "" {
			hdr.Set("MCP-Protocol-Version", v)
		}
	}

	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if hasID {
		b.mu.Lock()
		b.inflight[string(env.ID)] = cancel
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			delete(b.inflight, string(env.ID))
			b.mu.Unlock()
		}()
	}

	resp, err := b.post(rctx, msg, hdr)
	if err != nil {
		if hasID && ctx.Err() == nil && rctx.Err() == nil {
			b.reply(env.ID, -32603, b.explain(err))
		}
		return
	}
	defer resp.Body.Close()
	b.relay(env, hasID, resp)
}

// post sends a message, trying again while nothing is listening.
func (b *Bridge) post(ctx context.Context, msg []byte, hdr http.Header) (*http.Response, error) {
	deadline := time.Now().Add(dialRetryFor)
	for {
		resp, err := b.C.MCPPost(ctx, msg, hdr)
		if err == nil || !client.IsUnavailable(err) || time.Now().After(deadline) {
			return resp, err
		}
		select {
		case <-time.After(dialRetryEvery):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (b *Bridge) explain(err error) string {
	if client.IsUnavailable(err) {
		return "the wei daemon is not running (or this user may not use its socket); start it with: systemctl start weid"
	}
	return "could not reach the wei daemon: " + err.Error()
}

// relay writes the daemon's answer.
func (b *Bridge) relay(env envelope, hasID bool, resp *http.Response) {
	ct := resp.Header.Get("Content-Type")
	switch {
	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent:
		return
	case strings.HasPrefix(ct, "text/event-stream"):
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), maxMessage*2)
		var data []string
		flush := func() {
			if len(data) > 0 {
				b.write([]byte(strings.Join(data, "\n")), env)
				data = nil
			}
		}
		for sc.Scan() {
			l := sc.Text()
			switch {
			case l == "":
				flush()
			case strings.HasPrefix(l, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(l, "data:"), " "))
			}
		}
		flush()
	case strings.HasPrefix(ct, "application/json"):
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxMessage*2))
		if err != nil {
			if hasID {
				b.reply(env.ID, -32603, "the daemon's answer was cut off: "+err.Error())
			}
			return
		}
		b.write(body, env)
	default:
		// A refusal that isn't JSON-RPC (401, 403, 404, 413...): the client
		// is waiting for an answer to this request, so make one.
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		if hasID {
			b.reply(env.ID, -32603, fmt.Sprintf("the daemon refused the request (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(text))))
		}
		b.log("the daemon answered HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(text)))
	}
}

// write sends one JSON-RPC message as one line. It also learns the protocol
// version from an initialize result.
func (b *Bridge) write(msg []byte, env envelope) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, msg); err != nil {
		b.log("the daemon sent something that is not JSON")
		return
	}
	if env.Method == "initialize" {
		var res struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if json.Unmarshal(compact.Bytes(), &res) == nil && res.Result.ProtocolVersion != "" {
			b.mu.Lock()
			b.version = res.Result.ProtocolVersion
			b.mu.Unlock()
		}
	}
	compact.WriteByte('\n')
	b.wmu.Lock()
	defer b.wmu.Unlock()
	_, _ = b.Out.Write(compact.Bytes())
}

// reply writes a JSON-RPC error.
func (b *Bridge) reply(id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	m, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	b.wmu.Lock()
	defer b.wmu.Unlock()
	_, _ = b.Out.Write(append(m, '\n'))
}

func (b *Bridge) log(format string, args ...any) {
	if b.Logw != nil {
		fmt.Fprintf(b.Logw, "wei mcp: "+format+"\n", args...)
	}
}
