package vagrantcli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// `gossip push` is the person's side of Gossip's pushes (docs/gossip.md, "Pushing"): ask to push a machine's ref to a remote, see the cards that wait, answer them. The
// remote's policy decides whether a push goes by itself, waits for you, or is refused; what goes is signed by the daemon with a key of its own SSH agent, and the
// remote's credential is added on the way out: neither is ever in the plugin, or in anything these commands print.

// GossipPushCmd is `gossip push REMOTE MACHINE REF TO`.
type GossipPushCmd struct {
	Remote  string        `arg:"" help:"The remote to push to."`
	Machine string        `arg:"" help:"The machine whose ref goes (wei for the notes branch)."`
	Ref     string        `arg:"" help:"The machine's ref: a branch such as feature/x, or refs/wip/... or refs/tags/..."`
	To      string        `arg:"" help:"The remote's branch (such as wei/x) or a tag (refs/tags/v1)."`
	Force   bool          `name:"force" help:"Rewrite what the remote's branch has (a forced push with a lease on what it had). A rule never lets one go: you are asked."`
	Sign    string        `name:"sign" enum:"resign,squash," default:"" help:"Sign the commits another way than the rule says (only where the rule lets you choose): resign, or squash into one commit."`
	Wait    time.Duration `name:"wait" default:"0s" help:"When the push waits for you (a card), wait this long for an answer from the web UI or from 'gossip approve'."`
	pluginEnvFlag
}

func gossipPushWords(p api.GossipPush) string {
	to := strings.TrimPrefix(p.To, "refs/heads/")
	return fmt.Sprintf("%s/%s to %s:%s", cleanText(p.Machine, false), strings.TrimPrefix(p.Ref, "refs/heads/"), cleanText(string(p.Remote), false), cleanText(to, false))
}

// printGossipPush shows a push: what it is, what the policy said, what goes, and how it ended. Guest text (authors, subjects, file names) is cleaned.
func (s *session) printGossipPush(p api.GossipPush, full bool) {
	if s.ui.mr {
		s.ui.Record(p.ID, "gossip-push", string(p.Remote), p.Machine, p.Ref, p.To, p.State, p.Decision.Action, p.Sign, p.Key, fmt.Sprint(p.Preview.Commits), p.Pushed, p.Error)
		if full {
			for _, c := range p.Preview.List {
				s.ui.Record(p.ID, "gossip-push-commit", c.Commit, c.Author, c.Subject)
			}
			for _, f := range p.Preview.Flags {
				s.ui.Record(p.ID, "gossip-push-flag", f.Kind, f.File)
			}
		}
		return
	}
	line := fmt.Sprintf("%s  %-8s %s", p.ID, p.State, gossipPushWords(p))
	if p.Force {
		line += " (forced)"
	}
	s.ui.Say(cleanText(line, false))
	if !full {
		return
	}
	pv := p.Preview
	ff := "a fast-forward"
	if !pv.FastForward {
		ff = "NOT a fast-forward: it rewrites what the remote has"
	}
	s.ui.Say(fmt.Sprintf("  %-10s %d commit(s), %d file(s), %s; %s", "it brings", pv.Commits, pv.Files, humanBytes(pv.Bytes), ff))
	for i, c := range pv.List {
		label := ""
		if i == 0 {
			label = "commits"
		}
		s.ui.Say(cleanText(fmt.Sprintf("  %-10s %s  %s  (%s)", label, short12(c.Commit), c.Subject, c.Author), false))
	}
	if pv.ListTruncated {
		s.ui.Say(fmt.Sprintf("  %-10s and more", ""))
	}
	for i, f := range pv.Flags {
		label := ""
		if i == 0 {
			label = "FLAGGED"
		}
		what := f.Kind
		if f.File != "" {
			what += " in " + f.File
		}
		s.ui.Say(cleanText(fmt.Sprintf("  %-10s looks like a secret: %s", label, what), false))
	}
	if p.Decision.Reason != "" {
		s.ui.Say("  " + fmt.Sprintf("%-10s %s", "policy", cleanText(strings.ToUpper(p.Decision.Action)+": "+p.Decision.Reason, false)))
	}
	if p.Sign != "" && p.Sign != api.GossipSignNone {
		w := p.Sign
		if p.Key != "" {
			w += " with the key " + cleanText(p.Key, false)
		}
		if p.Committer != nil {
			w += ", as " + cleanText(p.Committer.Name+" <"+p.Committer.Email+">", false)
		}
		s.ui.Say(fmt.Sprintf("  %-10s %s", "signing", w))
	} else if p.Sign == api.GossipSignNone {
		s.ui.Say(fmt.Sprintf("  %-10s the commits go out as they are", "signing"))
	}
	if p.Error != "" {
		s.ui.Say(fmt.Sprintf("  %-10s %s", "why", cleanText(p.Error, false)))
	}
	if p.Pushed != "" {
		s.ui.Say(fmt.Sprintf("  %-10s the remote's branch is at %s", "result", short12(p.Pushed)))
	}
	if p.State == api.GossipPushWaiting && p.ExpiresAt != nil {
		s.ui.Say(fmt.Sprintf("  %-10s answer before %s", "card", p.ExpiresAt.Local().Format("2006-01-02 15:04")))
	}
}

func short12(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// gossipPushRefusal adds to gossipRefusal what the codes of a push say to do next.
func (s *session) gossipPushRefusal(err error, remote string) error {
	var ce *client.Error
	if errors.As(err, &ce) {
		switch ce.Code {
		case api.CodeGossipNotFastForward:
			return failf("%s\nTo rewrite what the remote's branch has, ask for it: --force (you are asked, and the push is made with a lease on what the remote had).", ce.Message)
		case api.CodeGossipNoIdentity:
			return failf("%s\n`%s gossip remote set %s --committer 'Name <email>'` says who the commits go out as.", ce.Message, s.a.Prog, remote)
		case api.CodeGossipNoKey:
			return failf("%s\nThe daemon signs with a key of its own SSH agent: name the agent in the daemon's configuration (ssh_agent.socket) and add an Ed25519 key to it.", ce.Message)
		case api.CodeGossipNoCredential:
			return failf("%s\n`%s gossip remote credential %s --kind bearer` gives it one.", ce.Message, s.a.Prog, remote)
		case api.CodeGossipNothingToPush:
			return failf("Nothing to push: %s", ce.Message)
		case api.CodeGossipPushNotWaiting:
			return failf("%s", ce.Message)
		}
	}
	return s.gossipRefusal(err, remote)
}

func (c *GossipPushCmd) Run(s *session) error {
	req := api.GossipPushRequest{Remote: api.Name(c.Remote), Machine: c.Machine, Ref: c.Ref, To: c.To, Force: c.Force, Sign: c.Sign}
	if errs := api.GossipPushRequestErrors(req); len(errs) > 0 {
		return failf("%s", gossipFieldLines(errs))
	}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.RequestGossipPush(s.ctx, env, req)
	if err != nil {
		return s.gossipPushRefusal(err, c.Remote)
	}
	s.printGossipPush(p, true)
	deadline := time.Now().Add(c.Wait)
	said := false
	for p.State == api.GossipPushRunning || p.State == api.GossipPushWaiting && time.Now().Before(deadline) {
		if p.State == api.GossipPushWaiting && !said && !s.ui.mr {
			said = true
			s.ui.Say("Waiting for you: `" + s.a.Prog + " gossip approve " + p.ID + "` lets it go, `" + s.a.Prog + " gossip decline " + p.ID + "` ends it (or answer the card in the web UI).")
		}
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-time.After(time.Second):
		}
		if p, err = s.cl.GetGossipPush(s.ctx, env, p.ID); err != nil {
			return s.gossipPushRefusal(err, c.Remote)
		}
	}
	return s.gossipPushEnd(p)
}

// gossipPushEnd says how a push ended and fails (a non-zero exit) unless the remote has it, or a card still waits for you.
func (s *session) gossipPushEnd(p api.GossipPush) error {
	switch p.State {
	case api.GossipPushPushed:
		s.printGossipPush(p, true)
		s.ui.Say("Pushed: " + gossipPushWords(p) + ".")
		return nil
	case api.GossipPushWaiting:
		s.ui.Say("The push waits for you: `" + s.a.Prog + " gossip approve " + p.ID + "` lets it go, `" + s.a.Prog + " gossip decline " + p.ID + "` ends it.")
		return nil
	}
	s.printGossipPush(p, true)
	switch p.State {
	case api.GossipPushDenied:
		return &exitError{Code: 1, Msg: "Refused: " + cleanText(p.Error, false)}
	case api.GossipPushDeclined:
		return &exitError{Code: 1, Msg: "Declined: nothing was sent."}
	case api.GossipPushExpired:
		return &exitError{Code: 1, Msg: "Nobody answered the card in time: nothing was sent."}
	}
	return &exitError{Code: 1, Msg: "The push failed: " + cleanText(p.Error, false)}
}

// GossipPushesCmd is `gossip pushes [ID]`: the pushes, and the cards that wait.
type GossipPushesCmd struct {
	ID      string `arg:"" optional:"" help:"Show this push whole."`
	Waiting bool   `name:"waiting" help:"Only the cards that wait for you."`
	pluginEnvFlag
}

func (c *GossipPushesCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if c.ID != "" {
		p, err := s.cl.GetGossipPush(s.ctx, env, c.ID)
		if err != nil {
			return s.gossipPushRefusal(err, "")
		}
		s.printGossipPush(p, true)
		return nil
	}
	l, err := s.cl.ListGossipPushes(s.ctx, env)
	if err != nil {
		return s.gossipPushRefusal(err, "")
	}
	n := 0
	for _, p := range l.Pushes {
		if c.Waiting && p.State != api.GossipPushWaiting {
			continue
		}
		n++
		s.printGossipPush(p, c.Waiting)
	}
	if n == 0 && !s.ui.mr {
		if c.Waiting {
			s.ui.Say("No card waits for you.")
		} else {
			s.ui.Say("No push yet: `" + s.a.Prog + " gossip push REMOTE MACHINE REF TO` makes one.")
		}
	} else if l.Waiting > 0 && !c.Waiting && !s.ui.mr {
		s.ui.Say(fmt.Sprintf("%d card(s) wait for you: `%s gossip pushes --waiting` shows them.", l.Waiting, s.a.Prog))
	}
	return nil
}

// GossipApproveCmd and GossipDeclineCmd answer a card.
type GossipApproveCmd struct {
	ID   string `arg:"" help:"The push that waits."`
	Sign string `name:"sign" enum:"resign,squash," default:"" help:"Sign the commits another way than the rule says (only where the rule lets you choose)."`
	Wait bool   `name:"wait" help:"Wait for the push to end, and fail unless the remote has it."`
	pluginEnvFlag
}

func (c *GossipApproveCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.DecideGossipPush(s.ctx, env, c.ID, api.GossipPushDecision{Decision: "approve", Sign: c.Sign})
	if err != nil {
		return s.gossipPushRefusal(err, "")
	}
	for c.Wait && p.State == api.GossipPushRunning {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-time.After(time.Second):
		}
		if p, err = s.cl.GetGossipPush(s.ctx, env, p.ID); err != nil {
			return s.gossipPushRefusal(err, "")
		}
	}
	if p.State == api.GossipPushRunning {
		s.ui.Say("Approved: " + gossipPushWords(p) + " goes now (`" + s.a.Prog + " gossip pushes " + p.ID + "` says how it ended).")
		return nil
	}
	return s.gossipPushEnd(p)
}

type GossipDeclineCmd struct {
	ID string `arg:"" help:"The push that waits."`
	pluginEnvFlag
}

func (c *GossipDeclineCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.DecideGossipPush(s.ctx, env, c.ID, api.GossipPushDecision{Decision: "decline"})
	if err != nil {
		return s.gossipPushRefusal(err, "")
	}
	s.ui.Say("Declined: " + gossipPushWords(p) + " is not sent.")
	return nil
}
