package tstrial

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// AgentLink does what the daemon's engine does with a real machine, against an
// agent's socket on this computer: makes the link, and opens its stream.
func AgentLink(sock string, cfg api.LinkConfig) (net.Conn, error) {
	body, _ := json.Marshal(cfg)
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return nil, engine.Conflict("the agent can't be reached: %v", err)
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: agent\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", api.PathLink, len(body), body)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	c.Close()
	if resp.StatusCode != 200 {
		var e api.Error
		_ = json.Unmarshal(b, &e)
		return nil, engine.Conflict("%s", e.Message)
	}
	c, err = net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: agent\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", api.PathLinkStream, api.LinkUpgrade)
	br := bufio.NewReader(c)
	resp, err = http.ReadResponse(br, nil)
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		c.Close()
		return nil, engine.Conflict("the agent answered %d", resp.StatusCode)
	}
	_ = c.SetDeadline(time.Time{})
	return &bufConn{Conn: c, r: br}, nil
}

// AgentUnlink removes the link of an agent.
func AgentUnlink(sock string) error {
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(c, "DELETE %s HTTP/1.1\r\nHost: agent\r\nConnection: close\r\n\r\n", api.PathLink)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

var _ = bytes.NewReader
