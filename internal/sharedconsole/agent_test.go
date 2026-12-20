package sharedconsole

import (
	"bytes"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

func msgOf(typ uint32, n int) []byte { return spice.AgentMessage(typ, bytes.Repeat([]byte{7}, n)) }

// The parser knows where a message starts, whatever way the stream is cut into chunks: a viewer that joins in the middle of a message
// starts at the next one.
func TestAgentParserFindsMessageStarts(t *testing.T) {
	a, b := msgOf(4, 100), msgOf(6, 0)
	stream := append(append([]byte(nil), a...), b...)
	for cut := 1; cut < len(stream); cut++ {
		var p agentParser
		first1, err := p.feed(stream[:cut])
		if err != nil || first1 != 0 {
			t.Fatalf("cut %d: first chunk starts at %d, %v", cut, first1, err)
		}
		first2, err := p.feed(stream[cut:])
		if err != nil {
			t.Fatal(err)
		}
		// The second chunk has a start inside it exactly when the cut is inside the first message or on the start of the second.
		want := -1
		switch {
		case cut < len(a):
			want = len(a) - cut
		case cut == len(a):
			want = 0
		}
		if first2 != want {
			t.Fatalf("cut %d: the second chunk's first start = %d, want %d", cut, first2, want)
		}
		if !p.idle() {
			t.Fatalf("cut %d: the parser is not idle at the end of whole messages", cut)
		}
	}
	// A header cut inside itself.
	var p agentParser
	if f, _ := p.feed(a[:10]); f != 0 {
		t.Fatalf("first = %d", f)
	}
	if p.idle() {
		t.Fatal("idle in the middle of a header")
	}
	if f, _ := p.feed(a[10:]); f != -1 || !p.idle() {
		t.Fatalf("first = %d, idle %v", f, p.idle())
	}
}

func TestAgentParserRefusesAMessageThatIsTooLarge(t *testing.T) {
	var p agentParser
	h := spice.AgentHeader{Protocol: 1, Type: 4, Size: spice.MaxAgentMessage + 1}
	if _, err := p.feed(h.Encode()); err == nil {
		t.Fatal("a message over the limit was taken")
	}
}

// A viewer's chunks reach the machine only as whole messages.
func TestAgentAssemblerGivesWholeMessagesOnly(t *testing.T) {
	a, b := msgOf(4, 5000), msgOf(8, 3)
	stream := append(append([]byte(nil), a...), b...)
	var asm agentAssembler
	var got [][]byte
	for i := 0; i < len(stream); i += 700 {
		m, err := asm.add(stream[i:min(i+700, len(stream))])
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, m...)
		if len(m) > 0 && i+700 < len(a) {
			t.Fatalf("a message was given before it was whole (at %d)", i)
		}
	}
	if len(got) != 2 || !bytes.Equal(got[0], a) || !bytes.Equal(got[1], b) {
		t.Fatalf("got %d messages", len(got))
	}
	if _, err := asm.add((spice.AgentHeader{Protocol: 1, Size: spice.MaxAgentMessage + 1}).Encode()); err == nil {
		t.Fatal("a message over the limit was taken")
	}
}

// A viewer that does not read does not hold anything up: what waits for it is bounded, and the push says when it is over.
func TestViewerQueueIsBounded(t *testing.T) {
	vm := &viewerMain{wake: make(chan struct{}, 1)}
	body := make([]byte, 1<<20)
	n := 0
	for vm.push(spice.MsgMainAgentData, body, true) {
		n++
		if n > 100 {
			t.Fatal("no bound")
		}
	}
	if n < 3 || n > 5 {
		t.Fatalf("%d MiB were queued before the viewer was given up", n)
	}
	// What waits for tokens is dropped when the agent goes.
	vm = &viewerMain{wake: make(chan struct{}, 1)}
	vm.push(spice.MsgMainAgentData, body, true)
	vm.push(spice.MsgMainMouseMode, []byte{1, 2, 3, 4}, false)
	vm.agentReset()
	if len(vm.q) != 1 || vm.q[0].typ != spice.MsgMainMouseMode || vm.qBytes != 4 {
		t.Fatalf("queue after the agent went: %+v (%d bytes)", vm.q, vm.qBytes)
	}
}

// The parser and the assembler read the same stream, whatever way it is cut: they agree on where messages end, and neither panics on
// bytes of a guest agent or a viewer that mean to harm.
func FuzzAgentStream(f *testing.F) {
	f.Add(msgOf(4, 100), uint8(7))
	f.Add(append(msgOf(6, 0), msgOf(7, 9)...), uint8(1))
	f.Add([]byte{1, 0, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}, uint8(3))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		n := int(step)%64 + 1
		var p agentParser
		var asm agentAssembler
		var whole int
		for i := 0; i < len(stream); i += n {
			chunk := stream[i:min(i+n, len(stream))]
			perr := func() error { _, err := p.feed(chunk); return err }()
			msgs, aerr := asm.add(chunk)
			for _, m := range msgs {
				whole += len(m)
			}
			if (perr == nil) != (aerr == nil) {
				t.Fatalf("the parser says %v and the assembler %v", perr, aerr)
			}
			if perr != nil {
				return
			}
		}
		// What the assembler gave back and what it still holds is all of the stream, and it holds something exactly when the parser is
		// in the middle of a message.
		if whole+len(asm.buf) != len(stream) {
			t.Fatalf("%d bytes in whole messages and %d held, of %d", whole, len(asm.buf), len(stream))
		}
		if p.idle() != (len(asm.buf) == 0) {
			t.Fatalf("parser idle %v, assembler holds %d", p.idle(), len(asm.buf))
		}
	})
}
