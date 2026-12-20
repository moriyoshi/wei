package mcpserver_test

import (
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

func callAudio(t *testing.T, cs *mcp.ClientSession, args map[string]any) (text string, isErr bool, wavs [][]byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "screen_audio_capture", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			b.WriteString(c.Text)
		case *mcp.AudioContent:
			if c.MIMEType != "audio/wav" {
				t.Errorf("a %s clip", c.MIMEType)
			}
			wavs = append(wavs, c.Data)
		}
	}
	return b.String(), res.IsError, wavs
}

func soundRig(t *testing.T, enable bool) (*rig, *mcp.ClientSession, string, *screentest.Sound) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	disp, err := r.eng.Fake.DesktopDisplay("shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	return r, cs, h, disp.Sound()
}

// play puts a tone into the machine's sound for as long as done is not closed.
func play(snd *screentest.Sound, amp int, done <-chan struct{}) {
	chunk := screentest.Tone(20, 440, amp)
	for {
		select {
		case <-done:
			return
		case <-time.After(20 * time.Millisecond):
			snd.Play(chunk)
		}
	}
}

func TestAudioCaptureGivesAWavOfWhatTheMachinePlays(t *testing.T) {
	r, cs, h, snd := soundRig(t, true)
	snd.Enable(true)
	done := make(chan struct{})
	go play(snd, 8000, done)
	defer close(done)
	text, isErr, wavs := callAudio(t, cs, map[string]any{"handle": h, "seconds": 2})
	if isErr || len(wavs) != 1 {
		t.Fatalf("%v %d clips\n%s", isErr, len(wavs), text)
	}
	w := wavs[0]
	if want := 44 + 2*16000*2; len(w) != want { // 2 s, 16 kHz, mono, 16 bits
		t.Fatalf("%d bytes, want %d", len(w), want)
	}
	if string(w[:4]) != "RIFF" || string(w[8:16]) != "WAVEfmt " || binary.LittleEndian.Uint16(w[22:]) != 1 || binary.LittleEndian.Uint32(w[24:]) != 16000 || binary.LittleEndian.Uint32(w[40:]) != uint32(len(w)-44) {
		t.Fatalf("header %x", w[:44])
	}
	peak := 0
	for i := 44; i+1 < len(w); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(w[i:])))
		if v < 0 {
			v = -v
		}
		peak = max(peak, v)
	}
	if peak < 6000 || peak > 9000 {
		t.Errorf("peak %d: a tone of amplitude 8000 should come out near that", peak)
	}
	for _, want := range []string{"2 seconds", "16000 Hz", "mono", "peak -", "RMS -"} {
		if !strings.Contains(text, want) {
			t.Errorf("the reply lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "silent") {
		t.Errorf("a tone is not silent:\n%s", text)
	}
	if snd.Listening() {
		t.Error("the machine's sound is still open after the capture")
	}
	if snd.Opens.Load() != 1 || snd.Closes.Load() != 1 {
		t.Errorf("opens %d closes %d", snd.Opens.Load(), snd.Closes.Load())
	}
	// stereo at 48 kHz
	_, isErr, wavs = callAudio(t, cs, map[string]any{"handle": h, "seconds": 1, "channels": 2, "sample_rate": 48000})
	if isErr || len(wavs) != 1 || len(wavs[0]) != 44+48000*2*2 || binary.LittleEndian.Uint16(wavs[0][22:]) != 2 {
		t.Fatalf("stereo clip: %v %d", isErr, len(wavs))
	}
	// the log says who recorded how long of which machine, and holds none of the sound
	log := r.log.String()
	for _, want := range []string{"tool=screen_audio_capture", "machine=shop/web", "audio_seconds=2", "result=ok"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "UklGR") || strings.Contains(log, "RIFF") {
		t.Fatalf("sound is in the log:\n%s", log)
	}
}

func TestAudioCaptureOfSilenceSaysSo(t *testing.T) {
	_, cs, h, snd := soundRig(t, true)
	snd.Enable(true)
	text, isErr, wavs := callAudio(t, cs, map[string]any{"handle": h, "seconds": 1})
	if isErr || len(wavs) != 1 || !strings.Contains(text, "silent") || !strings.Contains(text, "about 0.0 of those seconds") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	for _, b := range wavs[0][44:] {
		if b != 0 {
			t.Fatal("a silent clip has sound in it")
		}
	}
}

func TestAudioCaptureWithoutASoundDeviceIsRefusedClearly(t *testing.T) {
	_, cs, h, snd := soundRig(t, false)
	text, isErr, wavs := callAudio(t, cs, map[string]any{"handle": h, "seconds": 1})
	if !isErr || len(wavs) != 0 || !strings.Contains(text, "No sound device in this machine") || !strings.Contains(text, "own sound server") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if snd.Opens.Load() != 0 {
		t.Fatal("the machine's sound was opened")
	}
}

func TestAudioCaptureLimitsAndRefusals(t *testing.T) {
	_, cs, h, snd := soundRig(t, true)
	snd.Enable(true)
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"too long":       {map[string]any{"seconds": 31}, "seconds must be from 1 to 30"},
		"negative":       {map[string]any{"seconds": -1}, "seconds must be from 1 to 30"},
		"format":         {map[string]any{"format": "mp3"}, "format must be wav"},
		"channels":       {map[string]any{"channels": 6}, "channels must be 1 or 2"},
		"rate":           {map[string]any{"sample_rate": 44100}, "sample_rate must be 16000 or 48000"},
		"too large":      {map[string]any{"seconds": 30, "channels": 2, "sample_rate": 48000}, "the limit is"},
		"unknown handle": {map[string]any{"handle": "scr_0000000000000000"}, "no screen with that handle"},
	} {
		args := map[string]any{"handle": h}
		for k, v := range tc.args {
			args[k] = v
		}
		text, isErr, wavs := callAudio(t, cs, args)
		if !isErr || len(wavs) != 0 || !strings.Contains(text, tc.want) {
			t.Errorf("%s: %v\n%s", name, isErr, text)
		}
	}
	if snd.Opens.Load() != 0 {
		t.Error("a refused call opened the machine's sound")
	}
}

func TestAudioCaptureRunsOneAtATime(t *testing.T) {
	_, cs, h, snd := soundRig(t, true)
	snd.Enable(true)
	var wg sync.WaitGroup
	results := make([]string, 2)
	errs := make([]bool, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i], _ = callAudio(t, cs, map[string]any{"handle": h, "seconds": 2})
		}()
		time.Sleep(300 * time.Millisecond)
	}
	wg.Wait()
	busy := 0
	for i := range results {
		if errs[i] && strings.Contains(results[i], "Another recording is running") {
			busy++
		}
	}
	if busy != 1 {
		t.Fatalf("%d refused as busy: %q", busy, results)
	}
}

func TestAudioCaptureNeedsTheScreenScope(t *testing.T) {
	r := newRig(t)
	tok, err := r.tokens.Create(api.MCPTokenRequest{Name: "term", Environments: []string{"shop"}, Allow: []api.MCPAllow{api.AllowTerminal}})
	if err != nil {
		t.Fatal(err)
	}
	cs := r.connect(tok.Token, "")
	text, isErr, wavs := callAudio(t, cs, map[string]any{"handle": "scr_0000000000000000"})
	if !isErr || len(wavs) != 0 || !strings.Contains(strings.ToLower(text), "screen") {
		t.Fatalf("%v\n%s", isErr, text)
	}
}
