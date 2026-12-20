package vagrantcli

import (
	"fmt"
	"strings"
)

// GossipCmd is `gossip`: the environment's own Git repository, a plugin (docs/gossip.md). The machines push to it and fetch from it with Git; these
// commands read it as a person: who pushed what, the history of a ref and what it changes. A bare `gossip` is `gossip status`.
type GossipCmd struct {
	Status GossipStatusCmd `cmd:"" default:"withargs" help:"Shows the repository: its certificate, and the refs of every machine."`
	Log    GossipLogCmd    `cmd:"" help:"Shows the commits of one ref of one machine."`
	Diff   GossipDiffCmd   `cmd:"" help:"Shows the change a ref brings, or how it differs from another machine's ref."`
	Remote GossipRemoteCmd `cmd:"" help:"The repositories outside the environment that Gossip fetches from: add, show, change, remove, credentials, the push policy, proposals of the Vagrantfile."`
	Fetch  GossipFetchCmd  `cmd:"" help:"Fetches from a remote now (or from every remote with --all), into the environment's repository."`

	Push    GossipPushCmd    `cmd:"" help:"Pushes a machine's ref to a remote: the remote's policy lets it go, asks you, or refuses it. The commits are signed by the daemon, not the plugin."`
	Pushes  GossipPushesCmd  `cmd:"" help:"Lists the pushes, and the cards that wait for you."`
	Approve GossipApproveCmd `cmd:"" help:"Answers a card with yes: the push goes."`
	Decline GossipDeclineCmd `cmd:"" help:"Answers a card with no: nothing is sent."`
}

type GossipStatusCmd struct{ pluginEnvFlag }

type GossipLogCmd struct {
	Machine string `arg:"" help:"The machine that pushed it (or upstream)."`
	Ref     string `arg:"" optional:"" default:"main" help:"The ref: a branch name, or a full name such as refs/tags/v1."`
	Limit   int    `name:"limit" short:"n" default:"20" help:"The most commits to show (up to 200)."`
	pluginEnvFlag
}

type GossipDiffCmd struct {
	Machine string `arg:"" help:"The machine that pushed it."`
	Ref     string `arg:"" optional:"" default:"main" help:"The ref: a branch name, or a full name such as refs/tags/v1."`
	Against string `name:"against" help:"Compare with another machine's ref, MACHINE[:REF] (default REF), instead of with the ref's own parent."`
	pluginEnvFlag
}

// fullRef makes a branch name a full ref name; a name that begins with refs/ is left as it is.
func fullRef(r string) string {
	if strings.HasPrefix(r, "refs/") {
		return r
	}
	return "refs/heads/" + r
}

func (c *GossipStatusCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	st, err := s.cl.GossipStatus(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record(st.Name, "gossip-leaf", st.Leaf.State, st.Leaf.Serial)
		if st.AllURL != "" {
			s.ui.Record(st.Name, "gossip-url", st.AllURL, st.MeURL)
		}
		for _, m := range st.Machines {
			for _, r := range m.Refs {
				s.ui.Record(m.Machine, "gossip-ref", r.Ref, r.Commit, r.Subject)
			}
		}
		if st.Mount != nil {
			s.ui.Record(st.Name, "gossip-export", st.Mount.Export.State, fmt.Sprint(st.Mount.Export.Refs))
			for _, in := range st.Mount.Inboxes {
				s.ui.Record(in.Machine, "gossip-inbox", fmt.Sprint(in.Bundles), in.LastError)
				for _, f := range in.Refused {
					s.ui.Record(in.Machine, "gossip-inbox-refused", f.Name, f.Reason)
				}
			}
		}
		return nil
	}
	if st.AllURL != "" {
		// The Git URLs are the machines' (the host has none); said first, because it is what a reader of the guide looks for.
		s.ui.Say("Git URLs, for the machines (the host has none; it reads the repository with this command):")
		s.ui.Say("  fetch  " + st.AllURL)
		s.ui.Say("  push   " + st.MeURL)
	}
	line := fmt.Sprintf("%s: certificate %s", st.Name, st.Leaf.State)
	if st.Leaf.NotAfter != nil {
		line += " until " + st.Leaf.NotAfter.Local().Format("2006-01-02 15:04")
	}
	if st.Leaf.Error != "" {
		line += " (" + st.Leaf.Error + ")"
	}
	s.ui.Say(line)
	s.ui.Say(fmt.Sprintf("%d refs, %d bytes", st.Refs, st.Bytes))
	if mt := st.Mount; mt != nil {
		ex := fmt.Sprintf("shared mount: export %s, %d refs", mt.Export.State, mt.Export.Refs)
		if mt.Export.UpdatedAt != nil {
			ex += ", updated " + mt.Export.UpdatedAt.Local().Format("2006-01-02 15:04:05")
		}
		if mt.Export.Error != "" {
			ex += " (" + mt.Export.Error + ")"
		}
		s.ui.Say(ex)
		for _, in := range mt.Inboxes {
			l := fmt.Sprintf("  inbox of %s: %d bundles taken", in.Machine, in.Bundles)
			if in.LastError != "" {
				l += "; the last refusal: " + in.LastError
			}
			s.ui.Say(l)
			for _, f := range in.Refused {
				s.ui.Say(fmt.Sprintf("    skipped %s: %s", f.Name, f.Reason))
			}
		}
	}
	for _, m := range st.Machines {
		s.ui.Say(m.Machine + ":")
		for _, r := range m.Refs {
			s.ui.Say(fmt.Sprintf("  %-32s %.10s  %s", r.Ref, r.Commit, r.Subject))
		}
	}
	if st.Truncated {
		s.ui.Say("(the list is cut: there are more refs)")
	}
	return nil
}

func (c *GossipLogCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	lg, err := s.cl.GossipLog(s.ctx, env, c.Machine, fullRef(c.Ref), c.Limit)
	if err != nil {
		return err
	}
	for _, cm := range lg.Commits {
		if s.ui.mr {
			s.ui.Record(lg.Machine, "gossip-commit", cm.Commit, cm.Author, cm.Time.Format("2006-01-02T15:04:05Z"), cm.Subject)
			continue
		}
		s.ui.Say(fmt.Sprintf("%.10s  %s  %s  %s", cm.Commit, cm.Time.Local().Format("2006-01-02 15:04"), cm.Author, cm.Subject))
	}
	if lg.Truncated && !s.ui.mr {
		s.ui.Say("(more commits: raise --limit)")
	}
	return nil
}

func (c *GossipDiffCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	ref := fullRef(c.Ref)
	var bm, br string
	if c.Against != "" {
		bm, br, _ = strings.Cut(c.Against, ":")
		if bm == "" {
			return failf("--against %q: want MACHINE or MACHINE:REF", c.Against)
		}
		if br == "" {
			br = ref
		} else {
			br = fullRef(br)
		}
	}
	d, err := s.cl.GossipDiff(s.ctx, env, c.Machine, ref, bm, br)
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record(d.Machine, "gossip-diff", d.Commit, fmt.Sprint(d.Truncated), d.Diff)
		return nil
	}
	s.ui.Say(strings.TrimRight(d.Diff, "\n"))
	if d.Truncated {
		s.ui.Say("(the change is longer: it is cut here)")
	}
	return nil
}
