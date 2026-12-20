package guest

import (
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// tcpDialTimeout bounds the connect to the loopback port: a local connect is
// answered at once, so a longer wait means something is wrong (a full backlog).
const tcpDialTimeout = 5 * time.Second

// tcpOpen counts the connections of this session's program (one program serves
// one session).
var tcpOpen atomic.Int32

// serveTCP connects the stream the host opened to a port on this machine's
// loopback (see api/tcp.go). The agent runs as root and the host names only a
// port, so what can be reached is what listens on 127.0.0.1 or ::1 here, and
// nothing else.
func serveTCP(st *mux.Stream, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	reply := func(r api.TCPOpened) {
		b, _ := json.Marshal(r)
		_, _ = st.Write(append(b, '\n'))
	}
	// Like serveShell: the host reads the answer before the stream ends.
	refuse := func(r api.TCPOpened) {
		reply(r)
		_ = st.CloseWrite()
		_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
		drain(st)
	}
	_ = st.SetReadDeadline(time.Now().Add(15 * time.Second))
	line, err := api.ReadShellLine(st)
	_ = st.SetReadDeadline(time.Time{})
	if err != nil {
		logf("mux: tcp header: %v", err)
		return
	}
	var req api.TCPOpen
	if err := json.Unmarshal(line, &req); err != nil || req.Port < 1 || req.Port > 65535 {
		refuse(api.TCPOpened{Error: "bad port"})
		return
	}
	// The host enforces MaxTCPConns. This is the agent's own bound, twice that:
	// it ends a moment after the host's does (the host frees its place when it
	// closes, the agent when it has seen the close), and a host that closes and
	// at once opens again must not be refused for that.
	if int(tcpOpen.Add(1)) > 2*api.MaxTCPConns {
		tcpOpen.Add(-1)
		refuse(api.TCPOpened{Error: "too many connections are open in this machine (at most " + strconv.Itoa(2*api.MaxTCPConns) + ")"})
		return
	}
	defer tcpOpen.Add(-1)

	var c net.Conn
	var derr error
	for _, host := range []string{"127.0.0.1", "::1"} {
		d := net.Dialer{Timeout: tcpDialTimeout}
		if c, derr = d.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(req.Port))); derr == nil {
			break
		}
	}
	if derr != nil {
		refuse(api.TCPOpened{Refused: errors.Is(derr, syscall.ECONNREFUSED), Error: derr.Error()})
		return
	}
	reply(api.TCPOpened{OK: true})
	mux.Bridge(st, c)
}

func drain(st *mux.Stream) {
	buf := make([]byte, 512)
	for {
		if _, err := st.Read(buf); err != nil {
			return
		}
	}
}
