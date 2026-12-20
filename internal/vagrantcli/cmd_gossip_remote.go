package vagrantcli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// `gossip remote` is the person's side of Gossip's remotes (docs/gossip.md): repositories outside the environment that Gossip fetches from. The list is the
// daemon's, kept beside the plugin: the plugin never sees a credential, and the daemon makes the egress rule that lets it reach the remote (these
// commands print that rule). Only a person changes a remote; the commands refuse to run through a plain-http address of another computer.

// GossipRemoteCmd is `gossip remote`. A bare one is `gossip remote ls`.
type GossipRemoteCmd struct {
	List       GossipRemoteListCmd       `cmd:"" name:"ls" default:"withargs" help:"Lists the remotes, and the remotes that the Vagrantfile proposes."`
	Add        GossipRemoteAddCmd        `cmd:"" help:"Adds a remote: a name, an https address, how often to fetch from it, and what may be pushed to it."`
	Show       GossipRemoteShowCmd       `cmd:"" help:"Shows a remote: its address, credential (never the secret), fetches, push policy, and the egress rule the daemon made for it."`
	Set        GossipRemoteSetCmd        `cmd:"" help:"Changes a remote's address, how it is fetched, or its push policy."`
	Remove     GossipRemoteRemoveCmd     `cmd:"" name:"rm" help:"Removes a remote, its egress rule and its credential."`
	Credential GossipRemoteCredentialCmd `cmd:"" help:"Gives a remote a credential (the secret is read from a file or standard input, never an argument), or removes it with --clear."`
	Check      GossipRemoteCheckCmd      `cmd:"" help:"Asks a remote's push policy what it would do with a push: nothing is pushed."`
	Proposals  GossipRemoteProposalsCmd  `cmd:"" help:"Lists the remotes that the Vagrantfile proposes and nobody confirmed."`
	Confirm    GossipRemoteConfirmCmd    `cmd:"" help:"Shows a proposed remote and, when you agree, makes it a remote (the digest of what you saw is what is applied)."`
	Decline    GossipRemoteDeclineCmd    `cmd:"" help:"Turns a proposed remote down; it is not offered again while the Vagrantfile says the same."`
}

// ---- words ----

func gossipFetchWords(f api.GossipFetchSettings) string {
	if !f.Enabled {
		return "off (fetch by hand: `gossip fetch`)"
	}
	every := f.EverySeconds
	if every == 0 {
		every = 3600
	}
	return "every " + (time.Duration(every) * time.Second).String()
}

func gossipCredentialWords(c api.GossipCredential) string {
	switch c.Kind {
	case "", api.GossipCredNone:
		return "none"
	}
	w := c.Kind
	if c.User != "" {
		w += " (user " + cleanText(c.User, false) + ")"
	}
	if c.Set {
		return w + ", set"
	}
	return w + ", no secret yet"
}

func gossipLastFetchWords(f *api.GossipFetched) string {
	if f == nil {
		return "never"
	}
	at := f.At.Local().Format("2006-01-02 15:04")
	if !f.OK {
		return "failed " + at + ": " + cleanText(f.Error, false)
	}
	w := fmt.Sprintf("%s, %d refs", at, f.Refs)
	if f.By != "" {
		w += ", by " + cleanText(f.By, false)
	}
	return w
}

// gossipRuleWords says in a line what a push rule does.
func gossipRuleWords(r api.GossipPushRule) string {
	act := r.Action
	if act == "" {
		act = api.GossipActionAsk
	}
	var m []string
	add := func(k, v string) {
		if v != "" {
			m = append(m, k+" "+cleanText(v, false))
		}
	}
	add("from", r.From)
	add("machine", r.Machine)
	add("label", r.Label)
	add("kind", r.Kind)
	add("to", r.To)
	if r.Where.Commits > 0 {
		m = append(m, fmt.Sprintf("at most %d commits", r.Where.Commits))
	}
	if r.Where.Files > 0 {
		m = append(m, fmt.Sprintf("at most %d files", r.Where.Files))
	}
	if r.Where.Bytes > 0 {
		m = append(m, "at most "+humanBytes(r.Where.Bytes))
	}
	if r.Where.FF {
		m = append(m, "only a fast-forward")
	}
	out := act + " every push"
	if len(m) > 0 {
		out = act + " when " + strings.Join(m, ", ")
	}
	var more []string
	if r.Sign != "" {
		s := "sign: " + r.Sign
		if r.Key != "" {
			s += " with key " + cleanText(r.Key, false)
		}
		more = append(more, s)
	}
	if r.Protected != "" {
		more = append(more, "protected branches: "+r.Protected)
	}
	if r.Override != "" {
		more = append(more, "override: "+r.Override)
	}
	if r.Rate > 0 {
		more = append(more, fmt.Sprintf("%d an hour", r.Rate))
	}
	if len(more) > 0 {
		out += " (" + strings.Join(more, "; ") + ")"
	}
	return out
}

func gossipRuleOfRemoteWords(r *api.GossipRemoteRule) string {
	if r == nil {
		return "none (the plugin is off, or the daemon made no rule)"
	}
	w := fmt.Sprintf("%s: allows %s port %d", r.ID, cleanText(r.Host, false), r.Port)
	if r.Inspect {
		w += ", inspected (the daemon adds the credential on the way out)"
	}
	if r.FetchOnly {
		w += ", Git's read paths only (a push goes through it only while it goes)"
	}
	w += ", made by the daemon"
	if r.State != "" {
		w += " [" + cleanText(r.State, false) + "]"
	}
	return w
}

// printGossipRemote shows a remote as the daemon holds it. Nothing of a secret is in it: the credential line says only that one is set.
func (s *session) printGossipRemote(r api.GossipRemote) {
	if s.ui.mr {
		name := string(r.Name)
		s.ui.Record(name, "gossip-remote", r.URL, r.Credential.Kind, fmt.Sprint(r.Credential.Set), fmt.Sprint(r.Fetch.Enabled), r.Source)
		if r.Rule != nil {
			s.ui.Record(name, "gossip-remote-rule", r.Rule.ID, r.Rule.Host, fmt.Sprint(r.Rule.Port), fmt.Sprint(r.Rule.Inspect), fmt.Sprint(r.Rule.FetchOnly), r.Rule.State)
		}
		if f := r.LastFetch; f != nil {
			s.ui.Record(name, "gossip-remote-fetch", fmt.Sprint(f.OK), fmt.Sprint(f.Refs), f.At.UTC().Format("2006-01-02T15:04:05Z"), f.Error)
		}
		for i, p := range r.Push {
			s.ui.Record(name, "gossip-remote-push", strconv.Itoa(i+1), gossipRuleWords(p))
		}
		return
	}
	s.ui.Say(cleanText(string(r.Name)+"  "+r.URL, false))
	s.ui.Say(fmt.Sprintf("  %-13s %s", "address", fmt.Sprintf("%s port %d", cleanText(r.Host, false), r.Port)))
	if r.Source != "" {
		s.ui.Say(fmt.Sprintf("  %-13s %s", "made by", gossipSourceWords(r.Source)))
	}
	s.ui.Say(fmt.Sprintf("  %-13s %s", "credential", gossipCredentialWords(r.Credential)))
	s.ui.Say(fmt.Sprintf("  %-13s %s", "fetch", gossipFetchWords(r.Fetch)))
	s.ui.Say(fmt.Sprintf("  %-13s %s", "last fetch", gossipLastFetchWords(r.LastFetch)))
	if r.Namespace != "" {
		s.ui.Say(fmt.Sprintf("  %-13s %s (as the machines fetch it)", "refs", cleanText(r.Namespace, false)))
	}
	if r.Committer != nil {
		s.ui.Say(fmt.Sprintf("  %-13s %s", "commits as", cleanText(r.Committer.Name+" <"+r.Committer.Email+">", false)))
	} else {
		s.ui.Say(fmt.Sprintf("  %-13s not set (a push that signs needs it: `--committer 'Name <email>'`)", "commits as"))
	}
	s.ui.Say(fmt.Sprintf("  %-13s %s", "egress rule", gossipRuleOfRemoteWords(r.Rule)))
	if len(r.Push) == 0 {
		s.ui.Say(fmt.Sprintf("  %-13s none: every push asks you", "push policy"))
	}
	for i, p := range r.Push {
		label := ""
		if i == 0 {
			label = "push policy"
		}
		s.ui.Say(fmt.Sprintf("  %-13s %d. %s", label, i+1, gossipRuleWords(p)))
	}
}

func gossipSourceWords(src string) string {
	switch src {
	case "vagrantfile":
		return "the Vagrantfile proposed it, and you confirmed"
	case "person":
		return "you"
	}
	return cleanText(src, false)
}

func gossipChangeWords(c string) string {
	switch c {
	case api.GossipChangeNew:
		return "a new remote"
	case api.GossipChangeLooser:
		return "LOOSER than the remote you accepted: it widens what the remote may do"
	case api.GossipChangeTighter:
		return "tighter than the remote you accepted"
	case api.GossipChangeSame:
		return "the same as the remote you accepted"
	}
	return cleanText(c, false)
}

// printGossipProposal shows a proposal of the Vagrantfile. Its text is the project's: it is cleaned like a guest's.
func (s *session) printGossipProposal(p api.GossipRemoteProposal) {
	if s.ui.mr {
		name := string(p.Name)
		s.ui.Record(name, "gossip-proposal", p.URL, p.Change, p.State, p.Digest)
		for _, c := range p.Changes {
			s.ui.Record(name, "gossip-proposal-change", c)
		}
		for i, r := range p.Push {
			s.ui.Record(name, "gossip-proposal-push", strconv.Itoa(i+1), gossipRuleWords(r))
		}
		return
	}
	s.ui.Say(cleanText(string(p.Name)+"  "+p.URL, false) + "  [" + cleanText(p.State, false) + "]")
	s.ui.Say(fmt.Sprintf("  %-13s %s", "change", gossipChangeWords(p.Change)))
	for _, c := range p.Changes {
		s.ui.Say(fmt.Sprintf("  %-13s %s", "", cleanText(c, false)))
	}
	s.ui.Say(fmt.Sprintf("  %-13s %s", "fetch", gossipFetchWords(p.Fetch)))
	if len(p.Push) == 0 {
		s.ui.Say(fmt.Sprintf("  %-13s none: every push asks you", "push policy"))
	}
	for i, r := range p.Push {
		label := ""
		if i == 0 {
			label = "push policy"
		}
		s.ui.Say(fmt.Sprintf("  %-13s %d. %s", label, i+1, gossipRuleWords(r)))
	}
	s.ui.Say(fmt.Sprintf("  %-13s %s", "digest", cleanText(p.Digest, false)))
}

// ---- refusals ----

// gossipPointerFlags names the option or argument that each field of a remote's request comes from.
var gossipPointerFlags = []struct{ ptr, flag string }{
	{"/name", "NAME"}, {"/url", "URL"}, {"/fetch", "--fetch-every or --no-fetch"}, {"/push", "--push-rule"},
	{"/kind", "--kind"}, {"/user", "--user"}, {"/secret", "the secret"}, {"/digest", "the proposal's digest"},
	{"/committer", "--committer"}, {"/force", "--force"}, {"/sign", "--sign"}, {"/machine", "--machine"}, {"/ref", "--ref"}, {"/to", "--to"}, {"/labels", "--label"}, {"/commits", "--commits"},
	{"/files", "--files"}, {"/bytes", "--bytes"}, {"/fast_forward", "--ff"}, {"/flagged", "--flagged"}, {"/recent", "--recent"},
}

// gossipFieldLines turns the faults of a request into lines that name the field and the option it comes from. A fault of the rules of a file
// names the file's rule: `/push/2/action` is the third rule's action.
func gossipFieldLines(fields api.FieldErrors) string {
	var lines []string
	for _, f := range fields {
		name := flagOfPointer(f.Pointer, gossipPointerFlags)
		switch {
		case name != "" && f.Pointer != "":
			name += " (" + f.Pointer + ")"
		case f.Pointer != "":
			name = f.Pointer
		default:
			name = "the request"
		}
		lines = append(lines, name+": "+f.Reason)
	}
	return strings.Join(lines, "\n")
}

// gossipRefusal makes the refusal of the daemon readable: fields are named, and the codes of Gossip's remotes say what to do next. Nothing in the
// request is repeated (the credential's secret is in the one request, and not in anything that is printed).
func (s *session) gossipRefusal(err error, remote string) error {
	var ce *client.Error
	if !errors.As(err, &ce) {
		return err
	}
	msg := ce.Message
	if len(ce.Fields) > 0 {
		msg = gossipFieldLines(ce.Fields)
	}
	switch ce.Code {
	case api.CodeGossipRemoteExists:
		return failf("A remote named %s exists already: `%s gossip remote set %s` changes it, `%s gossip remote rm %s` removes it.", remote, s.a.Prog, remote, s.a.Prog, remote)
	case api.CodeGossipProposalChanged:
		return failf("The proposal of %s is not the one you were shown: the Vagrantfile changed it meanwhile. `%s gossip remote proposals` shows what it says now.", remote, s.a.Prog)
	case "plugin_off":
		return failf("%s (turn Gossip on: `%s plugin enable gossip`).", msg, s.a.Prog)
	}
	if len(ce.Fields) > 0 || ce.Code != "" {
		return failf("%s", msg)
	}
	return err
}

// ---- flags that several commands share ----

type gossipFetchFlags struct {
	FetchEvery string `name:"fetch-every" placeholder:"DURATION" xor:"fetch" help:"Fetch from the remote by itself this often (5m to 7d, such as 1h or 1d)."`
	NoFetch    bool   `name:"no-fetch" xor:"fetch" help:"Don't fetch by itself: only 'gossip fetch' does."`
}

type gossipPushFlags struct {
	PushRule string `name:"push-rule" placeholder:"FILE" xor:"policy" help:"The push policy: a YAML or JSON file with a list of rules (from, machine, label, kind, to, where, action, protected, sign, key, override, rate); - is standard input."`
	Policy   string `name:"policy" placeholder:"FILE" xor:"policy" help:"The same as --push-rule."`
}

type gossipCommitterFlag struct {
	Committer string `name:"committer" placeholder:"'NAME <EMAIL>'" help:"Who the commits of a re-signed or squashed push go out as (their authors are kept)."`
}

// identity parses `Name <email>`; nil when the flag was not given.
func (f *gossipCommitterFlag) identity() (*api.GossipIdentity, error) {
	if f.Committer == "" {
		return nil, nil
	}
	i := strings.LastIndex(f.Committer, "<")
	if i < 0 || !strings.HasSuffix(f.Committer, ">") {
		return nil, failf("--committer %q is not 'Name <email>'.", f.Committer)
	}
	id := &api.GossipIdentity{Name: strings.TrimSpace(f.Committer[:i]), Email: strings.TrimSpace(f.Committer[i+1 : len(f.Committer)-1])}
	if errs := api.GossipIdentityErrors("/committer", id); len(errs) > 0 {
		return nil, failf("%s", gossipFieldLines(errs))
	}
	return id, nil
}

// file is the file of rules that either name gave.
func (f *gossipPushFlags) file() string {
	if f.PushRule != "" {
		return f.PushRule
	}
	return f.Policy
}

// fetch makes the fetch settings that the flags say; nil when they say nothing.
func (f *gossipFetchFlags) fetch() (*api.GossipFetchSettings, error) {
	switch {
	case f.NoFetch:
		return &api.GossipFetchSettings{}, nil
	case f.FetchEvery != "":
		sec, err := parseFetchEvery(f.FetchEvery)
		if err != nil {
			return nil, err
		}
		return &api.GossipFetchSettings{Enabled: true, EverySeconds: sec}, nil
	}
	return nil, nil
}

func parseFetchEvery(v string) (int, error) {
	var d time.Duration
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 1 {
			return 0, failf("--fetch-every %q is not a duration such as 30m, 1h or 1d.", v)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, failf("--fetch-every %q is not a duration such as 30m, 1h or 1d.", v)
		}
	}
	if d < api.MinGossipFetchEvery*time.Second || d > api.MaxGossipFetchEvery*time.Second {
		return 0, failf("--fetch-every %q: from 5m to 7d (%d to %d seconds).", v, api.MinGossipFetchEvery, api.MaxGossipFetchEvery)
	}
	return int(d.Seconds()), nil
}

// maxPushRuleFile is as long as a file of rules may be: 64 rules are far less.
const maxPushRuleFile = 1 << 20

// readPushRules reads a file (or standard input for -) of push rules: a YAML or JSON list of the rules the API has, with no field it does not have.
func (s *session) readPushRules(path string) ([]api.GossipPushRule, error) {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(s.a.Stdin, maxPushRuleFile+1))
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, failf("--push-rule: the file %s can't be read: %v.", path, err)
	}
	if len(data) > maxPushRuleFile {
		return nil, failf("--push-rule: the file %s is too long for a list of rules.", path)
	}
	var doc any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, failf("--push-rule: %s is not YAML or JSON: %v.", path, err)
	}
	if doc == nil {
		return nil, nil // an empty file: no rule
	}
	if _, ok := doc.([]any); !ok {
		return nil, failf("--push-rule: %s holds %s; it must be a list of rules.", path, yamlKind(doc))
	}
	js, err := json.Marshal(doc)
	if err != nil {
		return nil, failf("--push-rule: %s can't be read as rules: %v.", path, err)
	}
	var rules []api.GossipPushRule
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rules); err != nil {
		return nil, failf("--push-rule: %s: %v.", path, err)
	}
	if errs := api.GossipPushErrors("/push", rules); len(errs) > 0 {
		return nil, failf("--push-rule: %s says:\n%s", path, gossipFieldLines(errs))
	}
	return rules, nil
}

func yamlKind(v any) string {
	switch v.(type) {
	case map[string]any:
		return "a mapping"
	case string:
		return "a string"
	}
	return "a single value"
}

// ---- ls, show ----

type GossipRemoteListCmd struct{ pluginEnvFlag }

func (c *GossipRemoteListCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	l, err := s.cl.ListGossipRemotes(s.ctx, env)
	if err != nil {
		return s.gossipRefusal(err, "")
	}
	if s.ui.mr {
		for _, r := range l.Remotes {
			s.printGossipRemote(r)
		}
		for _, p := range l.Proposals {
			s.printGossipProposal(p)
		}
		return nil
	}
	if len(l.Remotes) == 0 {
		s.ui.Say("No remote in environment " + env + ": `" + s.a.Prog + " gossip remote add NAME URL` makes one.")
	}
	for _, r := range l.Remotes {
		rule := "no rule"
		if r.Rule != nil {
			rule = "rule " + r.Rule.ID
			if r.Rule.State != "" {
				rule += " [" + cleanText(r.Rule.State, false) + "]"
			}
		}
		s.ui.Say(fmt.Sprintf("%-16s %-48s credential %-22s fetch %-14s last %s; %s", cleanText(string(r.Name), false), cleanText(r.URL, false),
			gossipCredentialWords(r.Credential), gossipFetchWords(r.Fetch), gossipLastFetchWords(r.LastFetch), rule))
	}
	if n := len(l.Proposals); n > 0 {
		s.ui.Say(fmt.Sprintf("%d proposal(s) of the Vagrantfile wait for you: `%s gossip remote proposals`.", n, s.a.Prog))
	}
	if l.Egress != "" && l.Egress != "ok" {
		s.ui.Say("Gossip has no way out for its remotes now: " + cleanText(l.Egress, false))
	}
	return nil
}

type GossipRemoteShowCmd struct {
	Name string `arg:"" help:"The remote."`
	pluginEnvFlag
}

func (c *GossipRemoteShowCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	r, err := s.cl.GetGossipRemote(s.ctx, env, c.Name)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.printGossipRemote(r)
	return nil
}

// ---- add, set, rm ----

type GossipRemoteAddCmd struct {
	Name string `arg:"" help:"The remote's name: letters, digits, - and _ (it is part of the names of its refs)."`
	URL  string `arg:"" name:"url" help:"The address: https://host/path/repo.git (no user name or password in it: that is the credential)."`
	gossipFetchFlags
	gossipPushFlags
	gossipCommitterFlag
	pluginEnvFlag
}

func (c *GossipRemoteAddCmd) Run(s *session) error {
	spec := api.GossipRemoteSpec{Name: api.Name(c.Name), URL: c.URL}
	var err error
	if spec.Committer, err = c.identity(); err != nil {
		return err
	}
	if spec.Fetch, err = c.fetch(); err != nil {
		return err
	}
	if c.file() != "" {
		if spec.Push, err = s.readPushRules(c.file()); err != nil {
			return err
		}
	}
	if api.GossipRemoteNameTaken(c.Name) {
		return failf("NAME: %q is not a name for a remote: it is a name that Gossip uses itself (%s).", c.Name, strings.Join(api.GossipRemoteNamesTaken, ", "))
	}
	if errs := api.GossipRemoteErrors("", spec); len(errs) > 0 {
		return failf("%s", gossipFieldLines(errs))
	}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	r, err := s.cl.AddGossipRemote(s.ctx, env, spec)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.ui.Say("Added the remote " + string(r.Name) + ".")
	s.printGossipRemote(r)
	if r.Credential.Kind == "" || r.Credential.Kind == api.GossipCredNone {
		s.ui.Say("It has no credential: for a private repository, `" + s.a.Prog + " gossip remote credential " + string(r.Name) + " --kind bearer` gives one.")
	}
	return nil
}

type GossipRemoteSetCmd struct {
	Name string `arg:"" help:"The remote."`
	URL  string `name:"url" help:"A new address."`
	gossipFetchFlags
	gossipPushFlags
	gossipCommitterFlag
	ClearPush bool `name:"clear-push-rule" help:"Remove the push policy: every push asks you."`
	pluginEnvFlag
}

func (c *GossipRemoteSetCmd) Run(s *session) error {
	fetch, err := c.fetch()
	if err != nil {
		return err
	}
	if c.file() != "" && c.ClearPush {
		return failf("--push-rule and --clear-push-rule exclude each other.")
	}
	var push []api.GossipPushRule
	if c.file() != "" {
		if push, err = s.readPushRules(c.file()); err != nil {
			return err
		}
	}
	who, err := c.identity()
	if err != nil {
		return err
	}
	if c.URL == "" && fetch == nil && c.file() == "" && !c.ClearPush && who == nil {
		return failf("Say what to change: --url, --fetch-every, --no-fetch, --push-rule, --clear-push-rule or --committer.")
	}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	cur, err := s.cl.GetGossipRemote(s.ctx, env, c.Name)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	req := api.GossipRemoteUpdate{URL: cur.URL, Fetch: &cur.Fetch, Push: cur.Push, Committer: cur.Committer}
	if who != nil {
		req.Committer = who
	}
	if c.URL != "" {
		req.URL = c.URL
	}
	if fetch != nil {
		req.Fetch = fetch
	}
	if c.file() != "" || c.ClearPush {
		req.Push = push
	}
	if errs := api.GossipRemoteErrors("", api.GossipRemoteSpec{Name: cur.Name, URL: req.URL, Fetch: req.Fetch, Push: req.Push, Committer: req.Committer}); len(errs) > 0 {
		return failf("%s", gossipFieldLines(errs))
	}
	r, err := s.cl.SetGossipRemote(s.ctx, env, c.Name, req)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.ui.Say("Changed the remote " + string(r.Name) + ".")
	s.printGossipRemote(r)
	return nil
}

type GossipRemoteRemoveCmd struct {
	Name string `arg:"" help:"The remote."`
	pluginEnvFlag
}

func (c *GossipRemoteRemoveCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DeleteGossipRemote(s.ctx, env, c.Name); err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.ui.Say("Removed the remote " + c.Name + ", its egress rule and its credential.")
	return nil
}

// ---- credential ----

// GossipRemoteCredentialCmd gives a remote its credential. The secret is read from a file or standard input (or typed at a terminal, not shown) and is never an
// argument: arguments are visible to every program on the computer and stay in the shell's history.
type GossipRemoteCredentialCmd struct {
	Name       string `arg:"" help:"The remote."`
	Kind       string `name:"kind" enum:"basic,bearer," default:"" help:"basic (a user name and a password or token) or bearer (a token that is sent as 'Authorization: Bearer')."`
	User       string `name:"user" help:"For basic: the user name (GitHub takes any name with a token as the password)."`
	SecretFile string `name:"secret-file" placeholder:"PATH" help:"Read the secret from this file; - is standard input. Without it the secret is read from standard input, or typed on the terminal (not shown)."`
	Clear      bool   `name:"clear" help:"Remove the credential."`
	// Secret and Extra take what a person might type to give the secret as an argument, so that it is refused and never echoed.
	Secret string   `name:"secret" hidden:"" help:"Refused: a secret on the command line is visible to every program on this computer."`
	Extra  []string `arg:"" optional:"" hidden:"" help:"Refused."`
	pluginEnvFlag
}

func (c *GossipRemoteCredentialCmd) Run(s *session) error {
	if c.Secret != "" || len(c.Extra) > 0 {
		return failf("The secret is never an argument (--secret, or a word after the remote's name): arguments are visible to every program on this computer and stay in the shell's history. Use --secret-file PATH, or give it on standard input. If you just typed a secret on a command line, delete that line from your history and revoke the secret.")
	}
	if c.Clear {
		if c.Kind != "" || c.User != "" || c.SecretFile != "" {
			return failf("--clear removes the credential: it goes with none of --kind, --user and --secret-file.")
		}
		env, err := s.pluginEnv(c.Env)
		if err != nil {
			return err
		}
		r, err := s.cl.DeleteGossipRemoteCredential(s.ctx, env, c.Name)
		if err != nil {
			return s.gossipRefusal(err, c.Name)
		}
		s.ui.Say("The credential of the remote " + string(r.Name) + " is removed.")
		s.printGossipRemote(r)
		return nil
	}
	if c.Kind == "" {
		return failf("--kind is required: basic or bearer (or --clear to remove the credential).")
	}
	if c.Kind == api.GossipCredBearer && c.User != "" {
		return failf("--user is for a basic credential: a bearer token has no user name.")
	}
	secret, err := s.gossipSecret(c.SecretFile)
	if err != nil {
		return err
	}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	r, err := s.cl.SetGossipRemoteCredential(s.ctx, env, c.Name, api.GossipCredentialRequest{Kind: c.Kind, User: c.User, Secret: secret})
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.ui.Say("The remote " + string(r.Name) + " has a " + c.Kind + " credential now; the daemon keeps the secret, and nothing shows it again.")
	s.printGossipRemote(r)
	return nil
}

// gossipSecret reads the secret from the one place the person named, and never from the command line itself. Whatever is printed from here on does
// not show it.
func (s *session) gossipSecret(file string) (string, error) {
	var raw string
	switch {
	case file != "" && file != "-":
		b, err := os.ReadFile(file)
		if err != nil {
			var pe *os.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return "", failf("--secret-file: the file %s can't be read: %v.", file, err)
		}
		raw = string(b)
	case file == "" && s.interactive():
		s.ui.Prompt("Secret (not shown): ")
		v, err := s.a.ReadSecret(s.a.Stdin)
		s.ui.Prompt("\n")
		if err != nil {
			return "", failf("No secret was entered.")
		}
		raw = v
	default:
		b, err := io.ReadAll(io.LimitReader(s.a.Stdin, api.MaxGossipSecretBytes+2))
		if err != nil {
			return "", failf("The secret could not be read from standard input.")
		}
		raw = string(b)
	}
	secret := strings.TrimRight(raw, "\r\n")
	s.ui.mask.Add(raw, secret)
	if secret == "" {
		return "", failf("The secret is empty: give it in --secret-file, or on standard input.")
	}
	if len(secret) > api.MaxGossipSecretBytes {
		return "", failf("The secret is longer than %d bytes: that is no token.", api.MaxGossipSecretBytes)
	}
	return secret, nil
}

// ---- check ----

type GossipRemoteCheckCmd struct {
	Name    string   `arg:"" help:"The remote."`
	Machine string   `name:"machine" required:"" help:"The machine that would push."`
	Ref     string   `name:"ref" required:"" help:"The machine's ref that would be pushed (such as feature/x)."`
	To      string   `name:"to" required:"" help:"The remote's branch it would go to (such as wei/x)."`
	Kind    string   `name:"kind" enum:"commits,snapshot,notes," default:"" help:"What goes: commits, snapshot or notes (default: what the policy treats as the usual)."`
	Labels  []string `name:"label" help:"A label of the machine (repeatable)."`
	Commits int      `name:"commits" help:"How many commits the push has."`
	Files   int      `name:"files" help:"How many files it changes."`
	Bytes   int64    `name:"bytes" help:"How many bytes it adds."`
	FF      bool     `name:"ff" help:"The push only adds commits to what the remote's branch has (a fast-forward)."`
	Flagged bool     `name:"flagged" help:"The preview found something that looks like a secret."`
	Recent  int      `name:"recent" help:"How many pushes the matching rule let go in the last hour."`
	pluginEnvFlag
}

func (c *GossipRemoteCheckCmd) Run(s *session) error {
	if c.Commits < 0 || c.Files < 0 || c.Bytes < 0 || c.Recent < 0 {
		return failf("--commits, --files, --bytes and --recent are counts: they are not negative.")
	}
	q := api.GossipPolicyQuery{Machine: c.Machine, Ref: c.Ref, To: c.To, Kind: c.Kind, Labels: c.Labels, Commits: c.Commits, Files: c.Files,
		Bytes: c.Bytes, FastForward: c.FF, Flagged: c.Flagged, Recent: c.Recent}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	d, err := s.cl.EvaluateGossipRemotePolicy(s.ctx, env, c.Name, q)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	if s.ui.mr {
		s.ui.Record(c.Name, "gossip-policy", d.Action, strconv.Itoa(d.Rule), d.Sign, d.Key, fmt.Sprint(d.Override), fmt.Sprint(d.Protected), d.Reason)
		return nil
	}
	which := "no rule matched: the default asks"
	if d.Rule >= 0 {
		which = fmt.Sprintf("rule %d", d.Rule+1)
	}
	s.ui.Say(fmt.Sprintf("%s (%s): %s", strings.ToUpper(d.Action), which, cleanText(d.Reason, false)))
	if d.Protected {
		s.ui.Say("  the branch is protected: a rule lets a push go there only when it says so (protected: allow).")
	}
	if d.Sign != "" {
		w := "  the commits go out: " + d.Sign
		if d.Key != "" {
			w += " with key " + cleanText(d.Key, false)
		}
		s.ui.Say(w)
	}
	if d.Override {
		s.ui.Say("  at the card you may choose another way to sign.")
	}
	s.ui.Say("Nothing was pushed.")
	return nil
}

// ---- proposals ----

type GossipRemoteProposalsCmd struct{ pluginEnvFlag }

func (c *GossipRemoteProposalsCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	l, err := s.cl.ListGossipRemotes(s.ctx, env)
	if err != nil {
		return s.gossipRefusal(err, "")
	}
	if len(l.Proposals) == 0 && !s.ui.mr {
		s.ui.Say("The Vagrantfile proposes no remote that waits for you.")
		return nil
	}
	for _, p := range l.Proposals {
		s.printGossipProposal(p)
	}
	if len(l.Proposals) > 0 && !s.ui.mr {
		s.ui.Say("Nothing of a proposal is in force: no egress rule, no fetch. `" + s.a.Prog + " gossip remote confirm NAME` makes one a remote; `decline NAME` turns it down.")
	}
	return nil
}

type GossipRemoteConfirmCmd struct {
	Name string `arg:"" help:"The proposed remote."`
	Yes  bool   `name:"yes" short:"y" help:"Confirm without asking: you have read what this command prints."`
	pluginEnvFlag
}

func (c *GossipRemoteConfirmCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	l, err := s.cl.ListGossipRemotes(s.ctx, env)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	var p *api.GossipRemoteProposal
	for i := range l.Proposals {
		if string(l.Proposals[i].Name) == c.Name {
			p = &l.Proposals[i]
		}
	}
	if p == nil {
		return failf("The Vagrantfile proposes no remote named %s (`%s gossip remote proposals` lists them).", c.Name, s.a.Prog)
	}
	s.printGossipProposal(*p)
	if !c.Yes {
		if !s.interactive() {
			return failf("Confirming a remote needs a confirmation: run it at a terminal, or give -y when you have read the proposal above.")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), "Make this a remote? The daemon will make an egress rule for its address and fetch from it. [y/N] ")
		if err != nil {
			return err
		}
		if !ok {
			return &exitError{Code: 1, Msg: "Not confirmed: nothing changed."}
		}
	}
	// The digest is the one of what was shown: a proposal that changed meanwhile is refused.
	r, err := s.cl.ConfirmGossipProposal(s.ctx, env, c.Name, p.Digest)
	if err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.ui.Say("Confirmed: " + string(r.Name) + " is a remote.")
	s.printGossipRemote(r)
	if r.Credential.Kind == "" || r.Credential.Kind == api.GossipCredNone {
		s.ui.Say("A Vagrantfile carries no credential: for a private repository, `" + s.a.Prog + " gossip remote credential " + string(r.Name) + " --kind bearer` gives one.")
	}
	return nil
}

type GossipRemoteDeclineCmd struct {
	Name string `arg:"" help:"The proposed remote."`
	pluginEnvFlag
}

func (c *GossipRemoteDeclineCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DeclineGossipProposal(s.ctx, env, c.Name); err != nil {
		return s.gossipRefusal(err, c.Name)
	}
	s.ui.Say("Declined the proposal of " + c.Name + ": it is not offered again while the Vagrantfile says the same.")
	return nil
}

// ---- fetch ----

// GossipFetchCmd is `gossip fetch`: fetch from a remote now, into the environment's repository (what comes is under refs/gossip/upstream/ for the machines).
type GossipFetchCmd struct {
	Remote string `arg:"" optional:"" help:"The remote to fetch from."`
	All    bool   `name:"all" help:"Fetch from every remote, one after the other."`
	pluginEnvFlag
}

func (c *GossipFetchCmd) Run(s *session) error {
	switch {
	case c.Remote != "" && c.All:
		return failf("--all fetches from every remote: it goes with no REMOTE.")
	case c.Remote == "" && !c.All:
		return failf("Name the REMOTE to fetch from, or give --all.")
	}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	names := []string{c.Remote}
	if c.All {
		l, err := s.cl.ListGossipRemotes(s.ctx, env)
		if err != nil {
			return s.gossipRefusal(err, "")
		}
		names = names[:0]
		for _, r := range l.Remotes {
			names = append(names, string(r.Name))
		}
		if len(names) == 0 {
			s.ui.Say("No remote to fetch from.")
			return nil
		}
	}
	failed := 0
	for _, n := range names {
		res, err := s.cl.FetchGossipRemote(s.ctx, env, n)
		if err != nil {
			if !c.All {
				return s.gossipRefusal(err, n)
			}
			failed++
			s.ui.Error(n + ": " + s.explain(s.gossipRefusal(err, n)))
			continue
		}
		if !res.Fetch.OK {
			failed++
			s.ui.Error(n + ": the fetch failed: " + cleanText(res.Fetch.Error, false))
			continue
		}
		if s.ui.mr {
			s.ui.Record(n, "gossip-fetch", strconv.Itoa(res.Fetch.Refs), fmt.Sprint(len(res.Refs)))
			continue
		}
		s.ui.Say(fmt.Sprintf("%s: fetched; %d refs (machines see them under refs/gossip/%s/).", n, res.Fetch.Refs, api.GossipUpstreamNamespace))
		const show = 20
		for i, r := range res.Refs {
			if i == show {
				s.ui.Say(fmt.Sprintf("  (and %d more)", len(res.Refs)-show))
				break
			}
			s.ui.Say(fmt.Sprintf("  %-40s %.10s  %s", cleanText(r.Ref, false), r.Commit, cleanText(r.Subject, false)))
		}
	}
	if failed > 0 {
		return &exitError{Code: 1}
	}
	return nil
}
