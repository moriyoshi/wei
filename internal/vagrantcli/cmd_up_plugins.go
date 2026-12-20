package vagrantcli

import (
	"bufio"
	"fmt"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// `up --enable-plugin NAME` turns a plugin on in the environment before its machines start, as `plugin enable NAME` would, with the same words: the
// manifest and permissions are printed, the person accepts them (or gives -y), and the hash that was shown is the one sent. Everything is read and
// asked before anything is made, so a no leaves the environment as it was. The plugins are turned on after the specification is stored and before
// the machines start (the daemon starts a plugin's relays with the first machine that runs). Only the plugins that ship with the daemon are offered:
// a third-party plugin has a scope to choose and a review of its own, which stay with `plugin enable` (see .agents/docs/design/launch-plugins.md).

// upPlugin is a plugin that `up` turns on, with the request that accepts what was shown.
type upPlugin struct {
	p   api.Plugin
	req api.PluginSetRequest
}

// shippedAsPlugin makes the plugin the words of `plugin enable` are written for, out of what a daemon says of a built-in before the environment
// has it.
func shippedAsPlugin(sp api.ShippedPlugin) api.Plugin {
	return api.Plugin{Name: sp.Name, Title: sp.Title, Description: sp.Description, State: api.PluginOff, Manifest: sp.Manifest, Source: sp.Source}
}

// planPlugins checks the names, shows each plugin's manifest and asks. It makes nothing: it returns what to turn on once the environment has its
// specification. A plugin that is on in the environment already is left as it is, and said so.
func (s *session) planPlugins(env string, names []string, yes bool) ([]upPlugin, error) {
	var chosen []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			return nil, usagef("--enable-plugin: the name of a plugin is needed")
		}
		if slices.Contains(chosen, n) {
			return nil, usagef("--enable-plugin %s: listed twice", n)
		}
		chosen = append(chosen, n)
	}
	if len(chosen) == 0 {
		return nil, nil
	}
	shipped, err := s.cl.ShippedPlugins(s.ctx)
	if err != nil {
		return nil, failf("--enable-plugin: %s", s.explain(err))
	}
	byName := map[string]api.ShippedPlugin{}
	for _, sp := range shipped {
		byName[sp.Name] = sp
	}
	for _, n := range chosen {
		if _, ok := byName[n]; !ok {
			return nil, failf("--enable-plugin %s: no plugin of that name ships with this daemon. A third-party plugin is turned on after `%s up`, with `%s plugin enable %s --machines ...`", n, s.a.Prog, s.a.Prog, n)
		}
	}
	on := func(n string) bool {
		cur, err := s.cl.Plugin(s.ctx, env, n) // an environment that is not there yet has none on
		return err == nil && cur.Enabled
	}
	in := bufio.NewReader(s.a.Stdin) // one reader for every question
	// What a plugin needs is offered, never turned on by itself: on a terminal the person is asked, and otherwise the notice says what to add.
	for _, n := range slices.Clone(chosen) {
		for _, need := range pluginRequires(n) {
			if slices.Contains(chosen, need.Plugin) || on(need.Plugin) {
				continue
			}
			other, ok := byName[need.Plugin]
			if !ok {
				continue
			}
			cmd := s.a.Prog + " up --enable-plugin " + need.Plugin
			if s.ui.mr {
				s.ui.Record(n, "plugin-offer", need.Plugin, "off", cmd)
			} else {
				s.ui.Say(fmt.Sprintf("%s gets %s from %s (%s), which is off in environment %s.", n, need.Gives, other.Title, need.Plugin, env))
				s.ui.Say("  Without it " + need.Without + ". Add --enable-plugin " + need.Plugin + " to turn it on too.")
			}
			if yes || s.ui.mr || !s.interactive() {
				continue
			}
			ok, err := s.confirm(in, "Turn "+need.Plugin+" on too? [y/N] ")
			if err != nil {
				return nil, err
			}
			if ok {
				chosen = append([]string{need.Plugin}, chosen...) // before the plugin that needs it, as the web UI lists them
			}
		}
	}
	// What a plugin needs comes before it, whichever order the flags were in.
	slices.SortStableFunc(chosen, func(a, b string) int { return len(pluginRequires(a)) - len(pluginRequires(b)) })
	var plan []upPlugin
	for _, n := range chosen {
		if on(n) {
			s.ui.Say(fmt.Sprintf("Plugin %s is on in environment %s already: --enable-plugin leaves it as it is.", n, env))
			continue
		}
		p := shippedAsPlugin(byName[n])
		req, question := s.enableWords(env, p, yes)
		if !yes {
			ok, err := s.confirm(in, question)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, failf("%s is not turned on, so nothing was made", n)
			}
		}
		plan = append(plan, upPlugin{p: p, req: req})
	}
	return plan, nil
}

// enablePlugins turns on what planPlugins collected, in its order. A plugin that was turned on stays on when a later one is refused: the
// environment exists by now, and `plugin disable` is how a person takes one back.
func (s *session) enablePlugins(env string, plan []upPlugin) error {
	for _, u := range plan {
		out, err := s.cl.SetPlugin(s.ctx, env, u.p.Name, u.req)
		if err != nil {
			return failf("--enable-plugin %s: %s", u.p.Name, s.explain(err))
		}
		s.ui.Say(fmt.Sprintf("Plugin %s is on: %s.", out.Name, pluginStateWords(out)))
	}
	return nil
}
