package gossip

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// CallbackSigner asks the daemon, through the callback socket, to sign a commit's text for a push (the callback `sign.sshsig`). The daemon decides whether a
// push of that id is under way and whether the commit is one of its own; the plugin only carries the text and gets the signature back. It never has a key.
func CallbackSigner(socket string) SignFunc {
	return func(ctx context.Context, push string, data []byte) ([]byte, error) {
		if socket == "" {
			return nil, errors.New("the plugin has no callback socket")
		}
		body, _ := json.Marshal(map[string]string{"push": push, "namespace": "git", "data": base64.StdEncoding.EncodeToString(data)})
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequestWithContext(ctx, "POST", "http://daemon/v1/sign/sshsig", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Transport: tr, Timeout: 2 * time.Minute}).Do(req)
		if err != nil {
			return nil, fmt.Errorf("the daemon did not answer: %w", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode != http.StatusOK {
			var e struct{ Error string }
			_ = json.Unmarshal(b, &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("the daemon answered %d", resp.StatusCode)
			}
			return nil, errors.New(CleanText(e.Error, 300))
		}
		var out struct {
			Signature string `json:"signature"`
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&out); err != nil || out.Signature == "" {
			return nil, errors.New("the daemon's signature can't be read")
		}
		return []byte(out.Signature), nil
	}
}
