package guest

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"runtime"
	"time"

	"github.com/moriyoshi/wei/api"
)

// RunGossip gathers on the interval the machine's spec says, until ctx ends (serveOn runs it, on Unix guests). Once a minute it asks the plugin what the
// machine's spec says; with `gather: interval` it makes the snapshots and sends them every interval_seconds (a minute at the least), with the same code as
// `wei-agent gossip gather`. A machine whose environment has no Gossip (no socket answers), or whose spec says `manual`, costs one failed local connection
// a minute and nothing is written. Nothing it does is said to anyone but the agent's log, once per kind of failure until it works again.
// gossipMinEvery is the least a spec's interval can be (the spec's own bound is the same; a test shortens it).
var gossipMinEvery = time.Minute

func (s *Server) RunGossip(ctx context.Context) {
	if runtime.GOOS == "windows" {
		return
	}
	o := s.opts.Gossip
	tick := s.opts.GossipTick
	if tick <= 0 {
		tick = time.Minute
	}
	runGossipLoop(ctx, o, tick, s.opts.Log)
}

func runGossipLoop(ctx context.Context, o GossipOptions, tick time.Duration, lg *log.Logger) {
	var last time.Time
	failed := ""
	say := func(msg string) {
		if msg != failed && lg != nil {
			lg.Printf("gossip: %s", msg)
		}
		failed = msg
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		keepGossipRoot(o, lg)
		_, b, err := gossipCall(o, "GET", "/v1/gather-config")
		if err != nil {
			failed = "" // the plugin is not there (or is not asked yet): nothing to say
			continue
		}
		var cfg api.GossipMachineConfig
		if json.Unmarshal(b, &cfg) != nil || cfg.Gather != api.GossipGatherInterval || len(cfg.Paths)+len(cfg.Notes) == 0 {
			continue
		}
		every := time.Duration(cfg.IntervalSeconds) * time.Second
		if every < gossipMinEvery {
			every = time.Duration(api.GossipDefaultInterval) * time.Second
		}
		if !last.IsZero() && time.Since(last) < every {
			continue
		}
		last = time.Now()
		var errb limitedText
		rc := gatherRun(ctx, cfg, cfg.Skip, gatherLimits{}, false, false, io.Discard, &errb, o)
		if rc != 0 {
			say(errb.String())
			continue
		}
		say("")
	}
}

// limitedText keeps the first 2 KiB written to it.
type limitedText struct{ b []byte }

func (l *limitedText) Write(p []byte) (int, error) {
	if room := 2048 - len(l.b); room > 0 {
		if len(p) > room {
			l.b = append(l.b, p[:room]...)
		} else {
			l.b = append(l.b, p...)
		}
	}
	return len(p), nil
}

func (l *limitedText) String() string { return string(l.b) }
