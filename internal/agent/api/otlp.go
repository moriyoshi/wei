package api

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// OpenTelemetry from applications in the machine over the host's session (the target "otlp",
// capability CapOTLP).
//
// The host opens a stream and sends one JSON line, OTLPOpen. From then on, and only until the host
// closes the stream, the agent listens for OTLP/HTTP on the machine's loopback (127.0.0.1:4318, and
// [::1]:4318 when there is one), so that a machine whose telemetry is off has no such port.
//
// The agent sends frames: a header of 6 bytes (the type, a flag byte, and the length of the payload,
// 4 bytes big endian) and the payload. A request an application made is one frame (type OTLPLogs,
// OTLPTraces or OTLPMetrics; the flag OTLPFlagJSON says the body is OTLP/JSON, else protobuf). The
// agent does not decode it: the host does, and checks it. There is no acknowledgement: the stream's own
// window holds the agent back when the host is slow, a bounded queue in the agent takes what comes
// meanwhile, and what does not fit is refused to the application (429 or 503) and counted (OTLPDrops).
const (
	MuxTargetOTLP = "otlp"
	// CapOTLP: the target "otlp" receives OTLP/HTTP.
	CapOTLP = "otlp/1"

	// The values of OTEL_EXPORTER_OTLP_ENDPOINT and OTEL_EXPORTER_OTLP_PROTOCOL that point a program of the machine at the
	// agent's receiver (what the daemon gives its terminals and the agent's login script fills in).
	OTLPExportEndpoint = "http://127.0.0.1:4318"
	OTLPExportProtocol = "http/protobuf"

	// OTLPProto is the version of this protocol.
	OTLPProto = 1
	// MaxOTLPBody bounds a frame's payload.
	MaxOTLPBody = 4 << 20
)

// Frame types, guest to host.
const (
	OTLPFrameHello   byte = 'h' // JSON OTLPHello: what is listened on
	OTLPFrameState   byte = 's' // JSON OTLPState: it can't listen (the stream ends)
	OTLPFrameDrops   byte = 'd' // JSON OTLPDrops since the last one
	OTLPFrameLogs    byte = 'L'
	OTLPFrameTraces  byte = 'T'
	OTLPFrameMetrics byte = 'M'
)

// OTLPFlagJSON is the flag of a data frame whose body is OTLP/JSON.
const OTLPFlagJSON byte = 1

// OTLPOpen is what the host sends first. Zero values are the agent's defaults.
type OTLPOpen struct {
	V          int `json:"v"`
	MaxBody    int `json:"max_body,omitempty"`
	QueueBytes int `json:"queue_bytes,omitempty"`
	QueueItems int `json:"queue_items,omitempty"`
	// BytesPerSecond and ReqPerSecond lower the agent's rates (bursts are the defaults).
	BytesPerSecond int `json:"bytes_rate,omitempty"`
	ReqPerSecond   int `json:"req_rate,omitempty"`
}

// OTLPHello says what the agent listens on.
type OTLPHello struct {
	Listen []string `json:"listen"`
}

// OTLPState says why the agent can't receive: "failing" with a reason (the port is taken, say).
type OTLPState struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// OTLPDrops is what the receiver refused since the last frame of this type.
type OTLPDrops struct {
	Rate   int64 `json:"rate,omitempty"`
	Queue  int64 `json:"queue,omitempty"`
	Size   int64 `json:"size,omitempty"`
	Format int64 `json:"format,omitempty"`
	Busy   int64 `json:"busy,omitempty"`
	// Accepted and Bytes are the requests and bytes taken since the last one, for the host's own figures.
	Accepted int64 `json:"accepted,omitempty"`
	Bytes    int64 `json:"bytes,omitempty"`
}

// WriteOTLPFrame writes one frame.
func WriteOTLPFrame(w io.Writer, typ, flags byte, payload []byte) error {
	if len(payload) > MaxOTLPBody {
		return errors.New("an OTLP frame over the limit")
	}
	buf := make([]byte, 6+len(payload))
	buf[0], buf[1] = typ, flags
	binary.BigEndian.PutUint32(buf[2:], uint32(len(payload)))
	copy(buf[6:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadOTLPFrame reads one frame; a payload over max (at most MaxOTLPBody) is an error, so that the host
// never allocates what a guest says.
func ReadOTLPFrame(r io.Reader, max int) (typ, flags byte, payload []byte, err error) {
	var h [6]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return 0, 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[2:])
	if max <= 0 || max > MaxOTLPBody {
		max = MaxOTLPBody
	}
	if int64(n) > int64(max) {
		return 0, 0, nil, fmt.Errorf("the guest sent an OTLP frame of %d bytes (the limit is %d)", n, max)
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, 0, nil, err
	}
	return h[0], h[1], payload, nil
}
