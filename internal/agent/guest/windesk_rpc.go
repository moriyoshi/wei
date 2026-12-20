package guest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The service and its helper in the user's session talk in lines of JSON on the
// helper's standard input and output, which the service made and handed to it:
// nobody else can open them, so there is nothing to protect with a name or an
// ACL. One request at a time.

type helperReq struct {
	ID        uint64                `json:"id"`
	Op        string                `json:"op"` // list, apps, open, switch, close, arrange, clipboard, display, clipseq
	Apps      *api.DesktopAppsQuery `json:"apps,omitempty"`
	Open      *api.DesktopOpen      `json:"open,omitempty"`
	Switch    *api.WindowSwitch     `json:"switch,omitempty"`
	Close     *api.WindowClose      `json:"close,omitempty"`
	Arrange   *api.WindowArrange    `json:"arrange,omitempty"`
	Clipboard *api.ClipboardRequest `json:"clipboard,omitempty"`
	Display   *displayReq           `json:"display,omitempty"`
}

type clipSeqResult struct {
	Seq uint32 `json:"seq"`
}

type helperResp struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Code   string          `json:"code,omitempty"`
	Status int             `json:"status,omitempty"`
	Error  string          `json:"error,omitempty"`
}

const maxHelperLine = 4 << 20

// helperServe answers requests until the input ends.
func helperServe(r io.Reader, w io.Writer, sys winSys) error {
	m := newDeskModel(sys)
	br := bufio.NewReaderSize(r, 64<<10)
	enc := json.NewEncoder(w)
	for {
		line, err := readLine(br, maxHelperLine)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var req helperReq
		resp := helperResp{}
		if err := json.Unmarshal(line, &req); err != nil {
			resp.Status, resp.Code, resp.Error = 400, api.CodeBadRequest, "invalid request"
		} else {
			resp.ID = req.ID
			res, err := helperDo(m, req)
			if err != nil {
				var c errCoded
				var bad badInput
				switch {
				case errors.As(err, &c):
					resp.Status, resp.Code, resp.Error = c.status, c.code, c.msg
				case errors.As(err, &bad):
					resp.Status, resp.Code, resp.Error = 400, api.CodeBadRequest, bad.Error()
				default:
					resp.Status, resp.Code, resp.Error = 500, api.CodeInternal, err.Error()
				}
			} else if resp.Result, err = json.Marshal(res); err != nil {
				resp.Status, resp.Code, resp.Error = 500, api.CodeInternal, err.Error()
			}
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
}

func readLine(br *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		part, err := br.ReadSlice('\n')
		out = append(out, part...)
		if len(out) > max {
			return nil, fmt.Errorf("a line longer than %d bytes", max)
		}
		switch {
		case err == nil:
			return out, nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF) && len(out) > 0:
			return out, nil
		default:
			return nil, err
		}
	}
}

func helperDo(m *deskModel, req helperReq) (any, error) {
	switch req.Op {
	case "list":
		s, err := m.look()
		if err != nil {
			return nil, err
		}
		return &s.list, nil
	case "apps":
		q := api.DesktopAppsQuery{}
		if req.Apps != nil {
			q = *req.Apps
		}
		if err := q.Validate(); err != nil {
			return nil, badf("%v", err)
		}
		return m.listApps(q)
	case "open":
		if req.Open == nil {
			return nil, badf("open: missing")
		}
		if err := req.Open.Validate(); err != nil {
			return nil, badf("%v", err)
		}
		return m.open(*req.Open)
	case "switch":
		if req.Switch == nil {
			return nil, badf("switch: missing")
		}
		if err := req.Switch.Validate(); err != nil {
			return nil, badf("%v", err)
		}
		return m.switchWindow(*req.Switch)
	case "arrange":
		if req.Arrange == nil {
			return nil, badf("arrange: missing")
		}
		if err := req.Arrange.Validate(); err != nil {
			return nil, badf("%v", err)
		}
		return m.arrange(*req.Arrange)
	case "clipboard":
		if req.Clipboard == nil {
			return nil, badf("clipboard: missing")
		}
		if err := req.Clipboard.Validate(); err != nil {
			return nil, badf("%v", err)
		}
		return m.clipboard(*req.Clipboard)
	case "display":
		if req.Display == nil {
			return nil, badf("display: missing")
		}
		return m.setDisplay(*req.Display)
	case "clipseq":
		return &clipSeqResult{Seq: m.sys.ClipSeq()}, nil
	case "close":
		if req.Close == nil {
			return nil, badf("close: missing")
		}
		if err := req.Close.Validate(); err != nil {
			return nil, badf("%v", err)
		}
		return m.closeWindow(*req.Close)
	}
	return nil, badf("unknown operation %q", req.Op)
}

// helperClient is the service's end.
type helperClient struct {
	mu   sync.Mutex
	w    io.Writer
	br   *bufio.Reader
	next uint64
	dead error
	// Every answer is read by a goroutine, so that a helper that stops
	// answering is given up on after the time the caller allows.
	replies chan helperReply
}

type helperReply struct {
	resp helperResp
	err  error
}

func newHelperClient(r io.Reader, w io.Writer) *helperClient {
	c := &helperClient{w: w, br: bufio.NewReaderSize(r, 64<<10), replies: make(chan helperReply, 1)}
	go func() {
		for {
			line, err := readLine(c.br, maxHelperLine)
			if err != nil {
				c.replies <- helperReply{err: err}
				return
			}
			var resp helperResp
			if err := json.Unmarshal(line, &resp); err != nil {
				c.replies <- helperReply{err: fmt.Errorf("the helper said something that isn't JSON")}
				return
			}
			c.replies <- helperReply{resp: resp}
		}
	}()
	return c
}

// call sends a request and decodes the result into out. A helper that fails to
// answer in time or breaks is dead for good (the caller starts another).
func (c *helperClient) call(req helperReq, out any, wait time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead != nil {
		return c.dead
	}
	c.next++
	req.ID = c.next
	b, _ := json.Marshal(req)
	if _, err := c.w.Write(append(b, '\n')); err != nil {
		c.dead = fmt.Errorf("the session helper is gone: %w", err)
		return c.dead
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select {
		case rp := <-c.replies:
			if rp.err != nil {
				c.dead = fmt.Errorf("the session helper is gone: %w", rp.err)
				return c.dead
			}
			if rp.resp.ID != req.ID {
				continue // the answer to a request that was given up on
			}
			if rp.resp.Code != "" {
				st := rp.resp.Status
				if st == 0 {
					st = http.StatusInternalServerError
				}
				return errCoded{st, rp.resp.Code, cut(rp.resp.Error, 512)}
			}
			if out == nil {
				return nil
			}
			return json.Unmarshal(rp.resp.Result, out)
		case <-t.C:
			c.dead = errors.New("the session helper did not answer")
			return c.dead
		}
	}
}

func (c *helperClient) alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dead == nil
}
