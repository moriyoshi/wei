package manifest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// The diff of an update (.agents/docs/design/third-party-plugins.md, "Updates and pinning"): what changes between the package a plugin runs and the one
// staged beside it, in the daemon's own words, the lines that give the plugin more first. Everything a publisher wrote that appears here (a name, a
// command) is cleaned and quoted; nothing is the publisher's sentence.

// Meta is what a package says about itself besides its manifest.
type Meta struct {
	// Version is the semantic version, Publisher the claim (cleaned), ImageSHA the digest of the image for this computer's architecture.
	Version, Publisher, ImageSHA string
	// Signer is the fingerprint of the key that signed the package ("" when it is not signed), and SignerName what the trust list calls that key
	// ("" when it is not listed; text for a person). Where a package is signed, the key is who the publisher is, and the claimed name is only a claim.
	Signer, SignerName string
}

// signerWords says a key as a person reads it: its name when the trust list has one, and its fingerprint.
func signerWords(fp, name string) string {
	if fp == "" {
		return "no signature"
	}
	if name != "" {
		return fmt.Sprintf("%q (%s)", ClipText(name), fp)
	}
	return fp + " (a key that is not on your trust list)"
}

// Diffed is what Compare finds.
type Diffed struct {
	Lines []api.PluginDiffLine
	// Widens: a line gives the plugin more. Elevated: one is an elevated permission.
	Widens, Elevated bool
	// Blocked are the refusals unless the person says they are meant.
	Blocked []api.PluginUpdateBlock
}

// CompareVersions orders two semantic versions by precedence (build metadata ignored): -1, 0 or 1. A text that is not a version is compared as text, so
// that the answer is still an order.
func CompareVersions(a, b string) int {
	pa, oka := parseVersion(a)
	pb, okb := parseVersion(b)
	if !oka || !okb {
		return strings.Compare(a, b)
	}
	for i := 0; i < 3; i++ {
		if pa.num[i] != pb.num[i] {
			if pa.num[i] < pb.num[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case pa.pre == "" && pb.pre == "":
		return 0
	case pa.pre == "":
		return 1
	case pb.pre == "":
		return -1
	}
	ida, idb := strings.Split(pa.pre, "."), strings.Split(pb.pre, ".")
	for i := 0; i < len(ida) && i < len(idb); i++ {
		x, y := ida[i], idb[i]
		nx, ex := strconv.ParseUint(x, 10, 64)
		ny, ey := strconv.ParseUint(y, 10, 64)
		switch {
		case ex == nil && ey == nil:
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
		case ex == nil:
			return -1 // a number is lower than text
		case ey == nil:
			return 1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(ida) < len(idb):
		return -1
	case len(ida) > len(idb):
		return 1
	}
	return 0
}

type version struct {
	num [3]uint64
	pre string
}

func parseVersion(s string) (version, bool) {
	if !CheckSemver(s) {
		return version{}, false
	}
	core, _, _ := strings.Cut(s, "+")
	core, pre, _ := strings.Cut(core, "-")
	var v version
	for i, f := range strings.Split(core, ".") {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return version{}, false
		}
		v.num[i] = n
	}
	v.pre = pre
	return v, true
}

// Compare says what the update changes. old and new are the manifests of the two packages (as the daemon reads them), om and nm what each says of itself.
func Compare(old, nw Manifest, om, nm Meta) Diffed {
	o, n := old.Normalize(), nw.Normalize()
	var d Diffed
	add := func(l api.PluginDiffLine) {
		d.Lines = append(d.Lines, l)
		if l.Widens {
			d.Widens = true
		}
		if l.Widens && l.Elevated {
			d.Elevated = true
		}
	}
	q := ClipText

	// Who and which version.
	switch cmp := CompareVersions(om.Version, nm.Version); {
	case cmp < 0:
		add(api.PluginDiffLine{Field: "/version", Change: api.PluginDiffChanged, Summary: fmt.Sprintf("The version goes from %s to %s.", q(om.Version), q(nm.Version)), Old: om.Version, New: nm.Version})
	case cmp > 0:
		add(api.PluginDiffLine{Field: "/version", Change: api.PluginDiffChanged, Summary: fmt.Sprintf("The version goes down, from %s to %s.", q(om.Version), q(nm.Version)), Old: om.Version, New: nm.Version, Widens: true})
		d.Blocked = append(d.Blocked, api.PluginUpdateBlock{Code: api.CodeVersionLower, Pointer: "/version",
			Reason:   fmt.Sprintf("%s is a lower version than the %s that is on: an older package may have the faults a newer one fixed", q(nm.Version), q(om.Version)),
			Override: "allow_downgrade"})
	default:
		if om.Version == nm.Version {
			add(api.PluginDiffLine{Field: "/version", Change: api.PluginDiffSame, Summary: fmt.Sprintf("The version is the same (%s), and the package is another file.", q(nm.Version)), Old: om.Version, New: nm.Version})
		}
	}
	claimChanged := om.Publisher != nm.Publisher
	claimLine := func(widens bool, tail string) {
		add(api.PluginDiffLine{Field: "/publisher/name", Change: api.PluginDiffChanged, Widens: widens, Old: om.Publisher, New: nm.Publisher,
			Summary: fmt.Sprintf("The package claims another publisher: %q instead of %q. %s", q(nm.Publisher), q(om.Publisher), tail)})
	}
	claimBlock := func() {
		d.Blocked = append(d.Blocked, api.PluginUpdateBlock{Code: api.CodePublisherChanged, Pointer: "/publisher/name",
			Reason:   fmt.Sprintf("the package claims %q, and the one that is on claims %q", q(nm.Publisher), q(om.Publisher)),
			Override: "allow_publisher_change"})
	}
	switch {
	case om.Signer == "" && nm.Signer == "":
		// Nobody signed either: the publisher is a claim, and a claim that changes is a change of who the person trusts.
		if claimChanged {
			claimLine(true, "A claim, which nothing has checked.")
			claimBlock()
		}
	case om.Signer == nm.Signer:
		// The same key signed both: the key is the publisher, and the claimed name is the publisher's own to change.
		if claimChanged {
			claimLine(false, "Both packages are signed by the same key.")
		}
	case nm.Signer == "":
		add(api.PluginDiffLine{Field: "/plugin.sig", Change: api.PluginDiffRemoved, Widens: true, Old: om.Signer,
			Summary: fmt.Sprintf("The package that is on is signed by %s, and this one is not signed.", signerWords(om.Signer, om.SignerName))})
		d.Blocked = append(d.Blocked, api.PluginUpdateBlock{Code: api.CodePublisherChanged, Pointer: "/plugin.sig",
			Reason:   fmt.Sprintf("the package that is on is signed by %s, and this one is not signed", signerWords(om.Signer, om.SignerName)),
			Override: "allow_publisher_change"})
		if claimChanged {
			claimLine(true, "A claim, which nothing has checked.")
		}
	case om.Signer == "":
		// The one that is on was not signed and this one is: signed is not worse; the claim is checked as it was.
		add(api.PluginDiffLine{Field: "/plugin.sig", Change: api.PluginDiffAdded, New: nm.Signer,
			Summary: fmt.Sprintf("The package is signed by %s; the one that is on is not signed.", signerWords(nm.Signer, nm.SignerName))})
		if claimChanged {
			claimLine(true, "A claim, which nothing has checked.")
			claimBlock()
		}
	default:
		add(api.PluginDiffLine{Field: "/plugin.sig", Change: api.PluginDiffChanged, Widens: true, Old: om.Signer, New: nm.Signer,
			Summary: fmt.Sprintf("The package is signed by another key: %s instead of %s.", signerWords(nm.Signer, nm.SignerName), signerWords(om.Signer, om.SignerName))})
		d.Blocked = append(d.Blocked, api.PluginUpdateBlock{Code: api.CodePublisherChanged, Pointer: "/plugin.sig",
			Reason:   fmt.Sprintf("the package is signed by %s, and the one that is on by %s", signerWords(nm.Signer, nm.SignerName), signerWords(om.Signer, om.SignerName)),
			Override: "allow_publisher_change"})
		if claimChanged {
			claimLine(true, "A claim, which nothing has checked.")
		}
	}
	if om.ImageSHA != nm.ImageSHA {
		add(api.PluginDiffLine{Field: "/image", Change: api.PluginDiffChanged, Summary: "The program in the container is another one (another image).", Old: shortSHA(om.ImageSHA), New: shortSHA(nm.ImageSHA)})
	}
	if !slices.Equal(o.Command, n.Command) {
		add(api.PluginDiffLine{Field: "/command", Change: api.PluginDiffChanged, Summary: fmt.Sprintf("The command it runs is %q instead of %q.", q(strings.Join(n.Command, " ")), q(strings.Join(o.Command, " "))),
			Old: q(strings.Join(o.Command, " ")), New: q(strings.Join(n.Command, " "))})
	}

	// Permissions: each id that is new or gone, in words.
	oldP, newP := map[string]bool{}, map[string]bool{}
	for _, p := range o.Permissions {
		oldP[p] = true
	}
	for _, p := range n.Permissions {
		newP[p] = true
	}
	for _, id := range n.Permissions {
		if oldP[id] {
			continue
		}
		kind, name, _ := strings.Cut(id, ":")
		cls := n.permissionClass(id)
		add(api.PluginDiffLine{Field: "/permissions/" + id, Change: api.PluginDiffAdded, Widens: true, Elevated: cls == api.PermissionElevated,
			Summary: "Now also asks for " + id + ": " + n.permissionWords(kind, name)})
	}
	for _, id := range o.Permissions {
		if newP[id] {
			continue
		}
		kind, name, _ := strings.Cut(id, ":")
		add(api.PluginDiffLine{Field: "/permissions/" + id, Change: api.PluginDiffRemoved, Summary: "No longer asks for " + id + ": " + o.permissionWords(kind, name)})
	}

	// Limits: a bigger one gives the plugin more of the computer.
	for _, l := range []struct {
		field       string
		before, aft int
		unit, what  string
	}{{"memory_mib", o.MemoryMiB, n.MemoryMiB, " MiB", "memory"}, {"cpus", o.CPUs, n.CPUs, "", "CPUs"}, {"processes", o.Processes, n.Processes, "", "processes and threads"}} {
		if l.before == l.aft {
			continue
		}
		w := l.aft > l.before
		verb := "goes down"
		if w {
			verb = "goes up"
		}
		add(api.PluginDiffLine{Field: "/limits/" + l.field, Change: api.PluginDiffChanged, Widens: w, Old: fmt.Sprint(l.before), New: fmt.Sprint(l.aft),
			Summary: fmt.Sprintf("The limit on %s %s, from %d%s to %d%s.", l.what, verb, l.before, l.unit, l.aft, l.unit)})
	}

	// Volumes.
	oldV, newV := map[string]Volume{}, map[string]Volume{}
	for _, v := range o.Volumes {
		oldV[v.Name] = v
	}
	for _, v := range n.Volumes {
		newV[v.Name] = v
	}
	for _, v := range n.Volumes {
		ov, had := oldV[v.Name]
		switch {
		case !had:
			add(api.PluginDiffLine{Field: "/volumes/" + v.Name, Change: api.PluginDiffAdded, Widens: true,
				Summary: fmt.Sprintf("A new volume %s, up to %s, at %s.", q(v.Name), humanBytes(v.QuotaBytes), q(v.Path)), New: humanBytes(v.QuotaBytes)})
		case ov.QuotaBytes != v.QuotaBytes:
			add(api.PluginDiffLine{Field: "/volumes/" + v.Name + "/quota_bytes", Change: api.PluginDiffChanged, Widens: v.QuotaBytes > ov.QuotaBytes, Old: humanBytes(ov.QuotaBytes), New: humanBytes(v.QuotaBytes),
				Summary: fmt.Sprintf("The size of the volume %s goes from %s to %s.", q(v.Name), humanBytes(ov.QuotaBytes), humanBytes(v.QuotaBytes))})
		}
		if had && ov.Path != v.Path {
			add(api.PluginDiffLine{Field: "/volumes/" + v.Name + "/path", Change: api.PluginDiffChanged, Old: q(ov.Path), New: q(v.Path),
				Summary: fmt.Sprintf("The volume %s is at %s instead of %s in the container.", q(v.Name), q(v.Path), q(ov.Path))})
		}
	}
	for _, v := range o.Volumes {
		if _, ok := newV[v.Name]; !ok {
			add(api.PluginDiffLine{Field: "/volumes/" + v.Name, Change: api.PluginDiffRemoved, Old: humanBytes(v.QuotaBytes),
				Summary: fmt.Sprintf("The volume %s is no longer used: what it holds stays in the environment until it is deleted.", q(v.Name))})
		}
	}

	// Endpoints: a caller that is new, or a bigger limit on one, is more; the rest is the plugin's own business.
	oldE := map[string]Endpoint{}
	for _, e := range o.Endpoints {
		oldE[e.Name] = e
	}
	newE := map[string]Endpoint{}
	for _, e := range n.Endpoints {
		newE[e.Name] = e
		oe, had := oldE[e.Name]
		if !had {
			add(api.PluginDiffLine{Field: "/endpoints/" + e.Name, Change: api.PluginDiffAdded, Widens: slices.Contains(e.Callers, api.PluginCallerMachine),
				Summary: fmt.Sprintf("A new endpoint %s, for %s.", q(e.Name), strings.Join(e.Callers, " and ")), New: strings.Join(e.Callers, ",")})
			continue
		}
		var what []string
		wide := false
		for _, c := range e.Callers {
			if !slices.Contains(oe.Callers, c) {
				wide = true
				what = append(what, "can now be called by "+c)
			}
		}
		for _, c := range oe.Callers {
			if !slices.Contains(e.Callers, c) {
				what = append(what, "can no longer be called by "+c)
			}
		}
		for _, l := range []struct {
			name        string
			before, aft int64
		}{{"largest request", int64(oe.MaxRequest), int64(e.MaxRequest)}, {"largest answer", int64(oe.MaxResponse), int64(e.MaxResponse)},
			{"calls a minute", int64(oe.Rate), int64(e.Rate)}, {"calls at once", int64(oe.Concurrent), int64(e.Concurrent)}} {
			if l.aft > l.before {
				wide = true
				what = append(what, fmt.Sprintf("takes more: %s goes from %d to %d", l.name, l.before, l.aft))
			} else if l.aft < l.before {
				what = append(what, fmt.Sprintf("%s goes from %d to %d", l.name, l.before, l.aft))
			}
		}
		if oe.Path != e.Path || !slices.Equal(oe.Methods, e.Methods) {
			what = append(what, fmt.Sprintf("answers %s %s instead of %s %s", q(strings.Join(e.Methods, "/")), q(e.Path), q(strings.Join(oe.Methods, "/")), q(oe.Path)))
		}
		if len(what) > 0 {
			add(api.PluginDiffLine{Field: "/endpoints/" + e.Name, Change: api.PluginDiffChanged, Widens: wide, Summary: "The endpoint " + q(e.Name) + " " + strings.Join(what, "; ") + "."})
		}
	}
	for _, e := range o.Endpoints {
		if _, ok := newE[e.Name]; !ok {
			add(api.PluginDiffLine{Field: "/endpoints/" + e.Name, Change: api.PluginDiffRemoved, Summary: fmt.Sprintf("The endpoint %s is gone.", q(e.Name))})
		}
	}

	// Settings.
	oldS := map[string]api.PluginSetting{}
	for _, s := range o.SettingDefs {
		oldS[s.Name] = s
	}
	newS := map[string]bool{}
	for _, s := range n.SettingDefs {
		newS[s.Name] = true
		os, had := oldS[s.Name]
		switch {
		case !had:
			add(api.PluginDiffLine{Field: "/settings/" + s.Name, Change: api.PluginDiffAdded, Summary: fmt.Sprintf("A new setting %s (%s, default %q).", q(s.Name), s.Type, q(s.Default)), New: q(s.Default)})
		case settingText(os) != settingText(s):
			add(api.PluginDiffLine{Field: "/settings/" + s.Name, Change: api.PluginDiffChanged, Old: settingText(os), New: settingText(s),
				Summary: fmt.Sprintf("The setting %s changes from %s to %s.", q(s.Name), settingText(os), settingText(s))})
		}
	}
	for _, s := range o.SettingDefs {
		if !newS[s.Name] {
			add(api.PluginDiffLine{Field: "/settings/" + s.Name, Change: api.PluginDiffRemoved, Summary: fmt.Sprintf("The setting %s is gone: what was set is dropped.", q(s.Name))})
		}
	}

	// Skills: instructions for the machines' coding agents. A new or changed skill is something the person should read again, so it leads the list.
	oldK := map[string]Skill{}
	for _, k := range o.Skills {
		oldK[k.Name] = k
	}
	newK := map[string]bool{}
	for _, k := range n.Skills {
		newK[k.Name] = true
		ok, had := oldK[k.Name]
		switch {
		case !had:
			add(api.PluginDiffLine{Field: "/skills/" + k.Name, Change: api.PluginDiffAdded, Widens: true, New: k.Name,
				Summary: fmt.Sprintf("A new skill %s gives the machines' coding agents instructions: %q.", q(k.Name), q(k.Description))})
		case skillKey(ok) != skillKey(k):
			add(api.PluginDiffLine{Field: "/skills/" + k.Name, Change: api.PluginDiffChanged, Widens: true, Old: k.Name, New: k.Name,
				Summary: fmt.Sprintf("The skill %s, which gives the machines' coding agents instructions, has other text.", q(k.Name))})
		}
	}
	for _, k := range o.Skills {
		if !newK[k.Name] {
			add(api.PluginDiffLine{Field: "/skills/" + k.Name, Change: api.PluginDiffRemoved, Summary: fmt.Sprintf("The skill %s is gone: the machines lose it.", q(k.Name))})
		}
	}

	// The widening lines first, each group in the order they were found.
	slices.SortStableFunc(d.Lines, func(a, b api.PluginDiffLine) int {
		switch {
		case a.Widens && !b.Widens:
			return -1
		case !a.Widens && b.Widens:
			return 1
		}
		return 0
	})
	if !d.Widens && !slices.ContainsFunc(d.Lines, func(l api.PluginDiffLine) bool {
		return strings.HasPrefix(l.Field, "/permissions/") || strings.HasPrefix(l.Field, "/limits/") || strings.HasPrefix(l.Field, "/endpoints/") || strings.HasPrefix(l.Field, "/volumes/") || strings.HasPrefix(l.Field, "/skills/")
	}) {
		d.Lines = append(d.Lines, api.PluginDiffLine{Field: "/permissions", Change: api.PluginDiffSame, Summary: "No change in what it may do."})
	}
	return d
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// settingText is a setting's declaration in a few words, for a line of the diff.
func settingText(s api.PluginSetting) string {
	t := s.Type
	switch s.Type {
	case api.PluginSettingInt:
		t = fmt.Sprintf("int %d to %d", ptr(s.Min), ptr(s.Max))
	case api.PluginSettingString:
		t = fmt.Sprintf("string of at most %d", s.MaxLength)
	case api.PluginSettingEnum:
		t = "one of " + ClipText(strings.Join(s.Values, ", "))
	}
	return fmt.Sprintf("%s, default %q", t, ClipText(s.Default))
}

func ptr(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// skillKey identifies a skill's description and files.
func skillKey(k Skill) string { return Manifest{Skills: []Skill{k}}.SkillsKey() }
