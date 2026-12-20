package remote

import (
	"context"
	"time"

	"github.com/moriyoshi/wei/internal/logstore"
)

func init() {
	logstore.Register("remote", func(o logstore.OpenOptions) (logstore.Store, error) { return NewClient(o.Socket), nil })
	logstore.Register("auto", func(o logstore.OpenOptions) (logstore.Store, error) { return NewAuto(o.Socket), nil })
}

var _ logstore.Describer = (*Client)(nil)

// Reason makes the client a logstore.Describer: why the program is not reachable, "" when it is. A client that
// has not been used yet tries once, so that the answer is true from the start.
func (c *Client) Reason() string {
	s := c.Status()
	if s.Up {
		return ""
	}
	if s.Err == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := c.connect(ctx); err == nil {
			return ""
		}
		s = c.Status()
	}
	return s.Err
}
