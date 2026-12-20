package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// OpenTelemetry eBPF Instrumentation (OBI) in a virtual machine, over the host's session (the target "obi", capability CapOBI;
// .agents/docs/design/obi.md). The agent runs OBI inside the machine, as root, for as long as the host's stream is open.
//
// The host opens a stream and sends one JSON line, OBIOpen: the version, the SHA-256, the size and the architecture of the program it holds.
// The agent checks the machine (Linux, root, the architecture, kernel 5.8 or newer, BTF) and answers one JSON line, OBIReply:
//
//   - "unsupported" with a reason: the machine can't run it. The stream ends.
//   - "ready": the agent has a file with that SHA-256 and size (kept under StateDir/obi).
//   - "need": the agent has not. The host then writes exactly OBIOpen.Size raw bytes. The agent hashes them as it writes them to a file of its own, and
//     refuses ("failing", "checksum") unless the SHA-256 is the one the host stated: the agent trusts that hash, and fetches nothing.
//     When the bytes are all there it answers "ready".
//
// After "ready" the agent starts OBI, exporting OTLP/HTTP to its own receiver (the "otlp" stream must be open for it to listen), keeps it running with a
// backoff, and sends one JSON line, OBIState, each time its state changes. The host ends it by closing the stream, and the agent kills OBI and waits for it.
const (
	MuxTargetOBI = "obi"
	// CapOBI: the target "obi" runs OBI in the machine.
	CapOBI = "obi/1"
	// OBIProto is the version of this protocol.
	OBIProto = 1
	// OBIDirName is the folder under StateDir where the agent keeps the program, as obi-<sha256>.
	OBIDirName = "obi"
	// MaxOBILine bounds a line of the protocol.
	MaxOBILine = 4 << 10
)

// States of OBIReply and OBIState.
const (
	OBIUnsupported = "unsupported"
	OBIReady       = "ready"
	OBINeed        = "need"
	OBIFailing     = "failing"
	OBIStarting    = "starting"
	OBIRunning     = "running"
)

// OBIOpen is what the host sends first.
type OBIOpen struct {
	V       int    `json:"v"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	// Arch is the architecture the program is built for ("amd64", "arm64").
	Arch string `json:"arch"`
}

// OBIReply is the agent's answer to OBIOpen (and to the bytes, when it asked for them).
type OBIReply struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// OBIState is what the agent says of the running OBI, whenever it changes.
type OBIState struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Restarts int    `json:"restarts,omitempty"`
}

// WriteOBILine writes one JSON line.
func WriteOBILine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// ReadOBILine reads one line (at most MaxOBILine bytes, one byte at a time so that nothing that follows it is consumed: the raw program comes next) into v.
func ReadOBILine(r io.Reader, v any) error {
	line := make([]byte, 0, 256)
	var one [1]byte
	for {
		if _, err := io.ReadFull(r, one[:]); err != nil {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
		if one[0] == '\n' {
			break
		}
		if len(line) >= MaxOBILine {
			return fmt.Errorf("a line of the OBI protocol is longer than %d bytes", MaxOBILine)
		}
		line = append(line, one[0])
	}
	return json.Unmarshal(line, v)
}
