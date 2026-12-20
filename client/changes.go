package client

import (
	"context"
	neturl "net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
)

// ChangesQuery says which entries of the change log to ask for. The zero value asks for the newest.
type ChangesQuery struct {
	Environment string
	// Machine is only the entries of this machine; Environment must be given with it.
	Machine string
	// Kinds are api.ChangeOperation, api.ChangeVolume, api.ChangeEgressRule, api.ChangeSSHServer (empty: all).
	Kinds []string
	// By is a class: api.ByPerson, api.ByVagrantfile, api.ByMachine or api.ByDaemon (empty: all).
	By           string
	Since, Until time.Time
	// Cursor is the NextCursor of the page before.
	Cursor string
	// Limit is how many (0: the server's default).
	Limit int
}

// Changes returns a page of the change log, newest first.
func (c *Client) Changes(ctx context.Context, q ChangesQuery) (api.ChangeList, error) {
	v := neturl.Values{}
	if q.Environment != "" {
		v.Set("environment", q.Environment)
	}
	if q.Machine != "" {
		v.Set("machine", q.Machine)
	}
	for _, k := range q.Kinds {
		v.Add("kind", k)
	}
	if q.By != "" {
		v.Set("by", q.By)
	}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339Nano))
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	path := "/changes"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out api.ChangeList
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}
