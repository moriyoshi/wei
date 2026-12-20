package screensession

import (
	"encoding/binary"
	"testing"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// agentMsg is one message of the agent protocol, with a body of the given size.
func agentMsg(typ uint32, body int) []byte {
	b := binary.LittleEndian.AppendUint32(nil, 1) // protocol
	b = binary.LittleEndian.AppendUint32(b, typ)
	b = binary.LittleEndian.AppendUint64(b, 0)
	b = binary.LittleEndian.AppendUint32(b, uint32(body))
	return append(b, make([]byte, body)...)
}

// agentData wraps a piece of the agent stream in a main channel message.
func agentData(mk func(uint16, int) []byte, piece []byte) []byte {
	m := mk(spice.MsgcMainAgentData, len(piece))
	copy(m[len(m)-len(piece):], piece)
	return m
}

func clipSniffed(miniHeader bool) *clipSniffer {
	lm := spice.LinkMess{}
	if miniHeader {
		lm.CommonCaps = spice.CapWords(spice.CommonCapMiniHeader)
	}
	return newClipSniffer(lm)
}

// A viewer's grab and its data are offers; its announcements, requests,
// releases and acknowledgements are not.
func TestOnlyAGrabAndTheDataOfAViewersClipboardAreOffers(t *testing.T) {
	for _, miniHeader := range []bool{true, false} {
		mk := full
		if miniHeader {
			mk = mini
		}
		s := clipSniffed(miniHeader)
		if s.feed(make([]byte, spice.TicketBytes)) {
			t.Fatal("the ticket is an offer")
		}
		for _, m := range [][]byte{
			mk(spice.MsgcAck, 4), mk(spice.MsgcPong, 12),
			agentData(mk, agentMsg(1, 40)), // announce
			agentData(mk, agentMsg(spice.AgentMsgClipboardRequest, 8)),
			agentData(mk, agentMsg(spice.AgentMsgClipboardRelease, 4)),
			// the body of another kind of message that reads as a grab
			mk(spice.MsgcAck, spice.AgentHeaderLen),
		} {
			if s.feed(m) {
				t.Errorf("mini=%v: counted as an offer: % x", miniHeader, m[:min(len(m), 24)])
			}
		}
		for _, typ := range []uint32{spice.AgentMsgClipboardGrab, spice.AgentMsgClipboard} {
			if !s.feed(agentData(mk, agentMsg(typ, 12))) {
				t.Errorf("mini=%v: agent message %d is not seen as an offer", miniHeader, typ)
			}
		}
	}
}

// The agent stream survives any cut, also when one agent message spans several
// channel messages and one channel message holds several agent messages.
func TestTheClipboardSnifferFollowsTheAgentStreamAcrossCuts(t *testing.T) {
	var agent []byte
	agent = append(agent, agentMsg(1, 40)...)
	agent = append(agent, agentMsg(spice.AgentMsgClipboardRequest, 8)...)
	// data whose body holds bytes that read as a grab header
	trap := agentMsg(spice.AgentMsgClipboardRequest, 40)
	copy(trap[spice.AgentHeaderLen:], agentMsg(spice.AgentMsgClipboardGrab, 0))
	agent = append(agent, trap...)
	agent = append(agent, agentMsg(spice.AgentMsgClipboardGrab, 8)...)

	for _, split := range []int{1, 3, 7, 20, 33, len(agent)} {
		var stream []byte
		stream = append(stream, make([]byte, spice.TicketBytes)...)
		for i := 0; i < len(agent); i += split {
			stream = append(stream, agentData(mini, agent[i:min(i+split, len(agent))])...)
		}
		for cut := 1; cut <= 11; cut += 2 {
			s := clipSniffed(true)
			var found []int
			for i := 0; i < len(stream); i += cut {
				if s.feed(stream[i:min(i+cut, len(stream))]) {
					found = append(found, i)
				}
			}
			if len(found) != 1 {
				t.Errorf("split %d cut %d: offers seen in the pieces starting at %v, want one", split, cut, found)
			}
		}
	}
}

func TestAClipboardStreamThatCannotBeFollowedCountsAsAnOffer(t *testing.T) {
	s := clipSniffed(true)
	s.feed(make([]byte, spice.TicketBytes))
	junk := mini(spice.MsgcAck, 0)
	binary.LittleEndian.PutUint32(junk[2:], spice.MaxMessageSize+1)
	if !s.feed(junk) || !s.feed([]byte{1}) {
		t.Error("an impossible message size is not noticed")
	}
	// an agent stream with an impossible size
	s = clipSniffed(true)
	s.feed(make([]byte, spice.TicketBytes))
	bad := agentMsg(1, 0)
	binary.LittleEndian.PutUint32(bad[16:], 1<<30)
	if !s.feed(agentData(mini, bad)) {
		t.Error("an agent message of a gigabyte is not noticed")
	}
}

// The daemon knows nothing at first, which counts as "a person may have
// offered"; a clearing makes it known; an offer after the clearing, or during
// it, makes it unknown again.
func TestTheDaemonRemembersWhetherAPersonMayHaveOfferedSinceTheLastClearing(t *testing.T) {
	m := New(fast())
	if !m.PersonMayHaveOffered("env", "win") {
		t.Fatal("after a restart nothing is known, which counts as offered")
	}
	m.ClipboardCleared("env", "win")
	if m.PersonMayHaveOffered("env", "win") {
		t.Fatal("nothing was offered since the clearing")
	}
	m.personOffered("env", "win")
	if !m.PersonMayHaveOffered("env", "win") {
		t.Fatal("an offer after the clearing was not noticed")
	}
	// an offer while the clearing is on its way is not forgotten by it
	m.personOffered("env", "win")
	m.ClipboardCleared("env", "win")
	m.PersonMayHaveOffered("env", "win") // asked again, now the answer is based on the new offer
	m.personOffered("env", "win")
	m.ClipboardCleared("env", "win")
	if !m.PersonMayHaveOffered("env", "win") {
		t.Fatal("an offer between the question and the clearing was forgotten")
	}
	// other machines are their own
	m.ClipboardCleared("env", "other")
	if !m.PersonMayHaveOffered("env", "another") {
		t.Fatal("a machine's clearing counts for another")
	}
}

// A viewer's grab on the main channel of a session is noticed by the session;
// other channels and other messages are not.
func TestAViewersGrabOnTheMainChannelIsNotedForTheMachine(t *testing.T) {
	goroutines(t)
	m := New(fast())
	m.ClipboardCleared("env", "vm")
	s, _, _ := open(t, m, "")
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	c.send(t, make([]byte, spice.TicketBytes))
	m.ClipboardCleared("env", "vm")
	c.send(t, agentData(mini, agentMsg(1, 40)))
	c.send(t, mini(spice.MsgcPong, 12))
	<-c.out
	<-c.out
	<-c.out
	if m.PersonMayHaveOffered("env", "vm") {
		t.Fatal("an announcement and a pong are not an offer")
	}
	c.send(t, agentData(mini, agentMsg(spice.AgentMsgClipboardGrab, 8)))
	<-c.out
	if !m.PersonMayHaveOffered("env", "vm") {
		t.Fatal("the grab was not noticed")
	}
	s.end("")
	c.waitClosed(t)
	wait()
}

// A watch is read-only and has no clipboard: a grab on its main channel is not a
// person's offer (and the watch's own server drops it).
func TestAWatchersGrabIsNotAPersonsOffer(t *testing.T) {
	goroutines(t)
	m := New(fast())
	defer m.Close()
	m.ClipboardCleared("env", "vm")
	ss, err := m.OpenWatch("o", "env", "vm", newScreen())
	if err != nil {
		t.Fatal(err)
	}
	s, ok := m.Get(ss.ID, "env", "vm")
	if !ok {
		t.Fatal("no watch")
	}
	c, wait := serve(t, s)
	c.send(t, link(spice.ChannelMain))
	<-c.out
	c.send(t, make([]byte, spice.TicketBytes))
	m.ClipboardCleared("env", "vm")
	c.send(t, agentData(mini, agentMsg(spice.AgentMsgClipboardGrab, 8)))
	<-c.out
	if m.PersonMayHaveOffered("env", "vm") {
		t.Fatal("a watcher's grab was counted as a person's offer")
	}
	s.end("")
	c.waitClosed(t)
	wait()
}
