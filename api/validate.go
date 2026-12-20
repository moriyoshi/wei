package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/egress/dest"
	"github.com/moriyoshi/wei/internal/kblayouts"
)

// Strict decoding works in two passes so that one request reports every
// problem at once, as the contract promises for `metadata.fields`:
//
//  1. A reflective walk over the raw JSON tree, guided by the Go types and
//     their `api:"..."` tags. It reports unknown fields, wrong JSON types,
//     missing required fields and every range, pattern and enum violation,
//     at any depth. encoding/json's DisallowUnknownFields can't be used: it
//     stops at the first problem.
//  2. Cross-field checks on the decoded value (duplicates, one primary
//     machine, addresses in their prefix, ...).
//
// Pass 2 still runs when pass 1 found problems, so the caller sees both
// kinds; its findings under a pointer that pass 1 already flagged are dropped
// because they would only be echoes of a zero value left by the bad input.

// Name and other patterns from the contract.
var patterns = map[string]*regexp.Regexp{
	"name": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`),
	// A machine name, or a pattern of a volume's member: the name's characters and * and ?.
	"machinepattern": regexp.MustCompile(`^[A-Za-z0-9*?][A-Za-z0-9_.*?-]{0,62}$`),
	"uploadid":       regexp.MustCompile(`^[0-9a-f]{64}$`),
	// A USB vendor or product id: four lower-case hexadecimal digits.
	"usbid":     regexp.MustCompile(`^[0-9a-f]{4}$`),
	"sha256":    regexp.MustCompile(`^[0-9a-f]{64}$`),
	"boxid":     regexp.MustCompile(`^[0-9a-f]{12,64}$`),
	"sshuser":   regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`),
	"username":  regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`),
	"abspath":   regexp.MustCompile(`^/[^\x00]*$`),
	"octalmode": regexp.MustCompile(`^0?[0-7]{3,4}$`),
	// A path inside a machine: "/x", or on a Windows machine "C:/x" or "C:\x".
	"guestpath": regexp.MustCompile(`^(/|[A-Za-z]:[\\/])[^\x00]*$`),
	// The name of a tree or a notes source of Gossip.
	"gossipsource": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`),
	"https":        regexp.MustCompile(`^https://[^\s\x00-\x1f\x7f]+$`),
	"envname":      regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`),
	"incuskey":     regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`),
	// The name of a parameter of a box.
	"parameter": regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`),
	// The name of a plugin (the path parameter of the plugin routes).
	"pluginname": regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`),
	"boxname":    regexp.MustCompile(`^[^#@\x00-\x20\x7f]+$`),
	// An entry of the catalog, without wei/.
	"catalogname": regexp.MustCompile(`^(catalog/)?[a-z](-?[a-z0-9]){0,30}$`),
	"locale":      regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`),
	"printable":   regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`),
	"oneline":     regexp.MustCompile(`^[^\x00-\x08\x0a-\x1f\x7f]+$`),
	"hostname": regexp.MustCompile(
		`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`),
}

// stringChecks are the patterns that a regular expression can't say: the function returns what is wrong with the string (a phrase that
// follows the field's name), or "". volumekey is a file's name in a config or secret volume (volumekey.go).
var stringChecks = map[string]func(string) string{
	"volumekey": func(s string) string { _, why := CleanVolumeKey(s); return why },
}

// ValidName reports whether s is a valid environment, machine or snapshot
// name. Anything that becomes part of a path or an Incus instance name must
// pass it first.
func ValidName(s string) bool { return patterns["name"].MatchString(s) }

// ValidUploadID reports whether s looks like an upload ID.
func ValidUploadID(s string) bool { return patterns["uploadid"].MatchString(s) }

// ValidBoxID reports whether s looks like a box ID.
func ValidBoxID(s string) bool { return patterns["boxid"].MatchString(s) }

// typeConstraints attach the contract's constraints to named types.
var typeConstraints = map[reflect.Type]string{
	reflect.TypeFor[Name]():            "pattern=name",
	reflect.TypeFor[BoxName]():         "pattern=boxname",
	reflect.TypeFor[UploadID]():        "pattern=uploadid",
	reflect.TypeFor[GuestPath]():       "pattern=guestpath,maxlen=4096",
	reflect.TypeFor[HostPath]():        "pattern=abspath,maxlen=4096",
	reflect.TypeFor[ProvisionerName](): "pattern=printable,minlen=1,maxlen=128",
	reflect.TypeFor[MachineType]():     "enum=container|vm",
	reflect.TypeFor[ProtocolName]():    "enum=tcp|udp",
	reflect.TypeFor[RunPolicy]():       "enum=once|always|never",
	reflect.TypeFor[ProvisionMode]():   "enum=auto|always|never",
	reflect.TypeFor[ScreenKind]():      "enum=console|desktop",
	reflect.TypeFor[Isolation]():       "enum=none|peers|alone",
	reflect.TypeFor[GossipTransport](): "enum=https|mount",
	reflect.TypeFor[GossipGather]():    "enum=manual|interval",
	reflect.TypeFor[EgressVia]():       "enum=proxy|transparent|none",
	reflect.TypeFor[PeerNetwork]():     "enum=filtered|routed|open",
}

type cons struct {
	required       bool
	min, max       *int64
	minlen, maxlen *int
	minitems       *int
	maxitems       *int
	patterns       []string
	enum           []string
	keyPattern     string
	elem           *cons
}

var consCache sync.Map // string -> *cons

func parseCons(tag string) *cons {
	if v, ok := consCache.Load(tag); ok {
		return v.(*cons)
	}
	c := &cons{}
	for _, item := range strings.Split(tag, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(item), "=")
		elemKey := strings.HasPrefix(k, "elem")
		target := c
		if elemKey {
			if c.elem == nil {
				c.elem = &cons{}
			}
			target, k = c.elem, strings.TrimPrefix(k, "elem")
		}
		num := func() int64 {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				panic("api: bad constraint " + item)
			}
			return n
		}
		switch k {
		case "":
		case "required":
			target.required = true
		case "min":
			n := num()
			target.min = &n
		case "max":
			n := num()
			target.max = &n
		case "minlen":
			n := int(num())
			target.minlen = &n
		case "maxlen":
			n := int(num())
			target.maxlen = &n
		case "minitems":
			n := int(num())
			target.minitems = &n
		case "maxitems":
			n := int(num())
			target.maxitems = &n
		case "pattern":
			if _, ok := patterns[v]; !ok && stringChecks[v] == nil {
				panic("api: unknown pattern " + v)
			}
			target.patterns = append(target.patterns, v)
		case "enum":
			target.enum = strings.Split(v, "|")
		case "keypattern":
			if v != "" {
				target.keyPattern = v
			}
		default:
			panic("api: unknown constraint " + item)
		}
	}
	consCache.Store(tag, c)
	return c
}

func mergeCons(a, b *cons) *cons {
	m := *a
	if b == nil {
		return &m
	}
	m.required = m.required || b.required
	pick := func(x, y *int64) *int64 {
		if y != nil {
			return y
		}
		return x
	}
	pickI := func(x, y *int) *int {
		if y != nil {
			return y
		}
		return x
	}
	m.min, m.max = pick(m.min, b.min), pick(m.max, b.max)
	m.minlen, m.maxlen, m.minitems = pickI(m.minlen, b.minlen), pickI(m.maxlen, b.maxlen), pickI(m.minitems, b.minitems)
	m.maxitems = pickI(m.maxitems, b.maxitems)
	m.patterns = append(slices.Clone(m.patterns), b.patterns...)
	if b.enum != nil {
		m.enum = b.enum
	}
	if b.keyPattern != "" {
		m.keyPattern = b.keyPattern
	}
	if b.elem != nil {
		m.elem = b.elem
	}
	return &m
}

type variantsProvider interface {
	variants() (string, map[string]any)
}

var variantsType = reflect.TypeFor[variantsProvider]()

type fieldInfo struct {
	name  string
	index int
	typ   reflect.Type
	cons  *cons
}

var fieldCache sync.Map // reflect.Type -> []fieldInfo

func structFields(t reflect.Type) []fieldInfo {
	if v, ok := fieldCache.Load(t); ok {
		return v.([]fieldInfo)
	}
	var out []fieldInfo
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" || !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		out = append(out, fieldInfo{name: name, index: i, typ: f.Type, cons: parseCons(f.Tag.Get("api"))})
	}
	fieldCache.Store(t, out)
	return out
}

type walker struct{ errs FieldErrors }

func (w *walker) add(ptr, format string, args ...any) {
	w.errs = append(w.errs, FieldError{Pointer: ptr, Reason: fmt.Sprintf(format, args...)})
}

func esc(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func join(ptr, token string) string { return ptr + "/" + esc(token) }

func (w *walker) walk(raw any, t reflect.Type, ptr string, fc *cons) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	c := fc
	if c == nil {
		c = &cons{}
	}
	if tc, ok := typeConstraints[t]; ok {
		c = mergeCons(parseCons(tc), fc)
	}
	if raw == nil && t.Kind() != reflect.Interface {
		w.add(ptr, "must not be null")
		return
	}
	if t == reflect.TypeOf(PluginRef{}) {
		// A plugin of `plugins` is a name or an object; what is in it (fields, digest, address) is checked by PluginRef.Validate, which names each field.
		switch raw.(type) {
		case string, map[string]any:
		default:
			w.add(ptr, "must be a name, or an object with a name and a sha256")
		}
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		m, ok := raw.(map[string]any)
		if !ok {
			w.add(ptr, "must be an object")
			return
		}
		if t.Implements(variantsType) {
			w.walkUnion(m, t, ptr)
			return
		}
		w.walkStruct(m, t, ptr)
	case reflect.String:
		s, ok := raw.(string)
		if !ok {
			w.add(ptr, "must be a string")
			return
		}
		w.checkString(s, ptr, c)
	case reflect.Int, reflect.Int32, reflect.Int64:
		n, ok := raw.(json.Number)
		if !ok {
			w.add(ptr, "must be an integer")
			return
		}
		v, err := n.Int64()
		if err != nil {
			w.add(ptr, "must be an integer")
			return
		}
		if c.min != nil && v < *c.min {
			w.add(ptr, "must be at least %d", *c.min)
		}
		if c.max != nil && v > *c.max {
			w.add(ptr, "must be at most %d", *c.max)
		}
	case reflect.Bool:
		if _, ok := raw.(bool); !ok {
			w.add(ptr, "must be a boolean")
		}
	case reflect.Slice:
		a, ok := raw.([]any)
		if !ok {
			w.add(ptr, "must be an array")
			return
		}
		if c.minitems != nil && len(a) < *c.minitems {
			w.add(ptr, "must have at least %d item(s)", *c.minitems)
		}
		if c.maxitems != nil && len(a) > *c.maxitems {
			w.add(ptr, "must have at most %d item(s)", *c.maxitems)
			return
		}
		for i, e := range a {
			w.walk(e, t.Elem(), join(ptr, strconv.Itoa(i)), c.elem)
		}
	case reflect.Map:
		m, ok := raw.(map[string]any)
		if !ok {
			w.add(ptr, "must be an object")
			return
		}
		for _, k := range sortedKeys(m) {
			kp := join(ptr, k)
			if c.keyPattern != "" && !patterns[c.keyPattern].MatchString(k) {
				w.add(kp, "invalid key %q", k)
			}
			w.walk(m[k], t.Elem(), kp, c.elem)
		}
	case reflect.Interface:
		// Free-form (ansible extra_vars): anything JSON is accepted.
	default:
		panic("api: unsupported type in spec: " + t.String())
	}
}

func (w *walker) checkString(s, ptr string, c *cons) {
	n := utf8.RuneCountInString(s)
	if c.minlen != nil && n < *c.minlen {
		w.add(ptr, "must be at least %d character(s) long", *c.minlen)
		return
	}
	if c.maxlen != nil && n > *c.maxlen {
		w.add(ptr, "must be at most %d characters long", *c.maxlen)
		return
	}
	if c.enum != nil && !slices.Contains(c.enum, s) {
		w.add(ptr, "must be one of: %s", strings.Join(c.enum, ", "))
		return
	}
	for _, p := range c.patterns {
		if check := stringChecks[p]; check != nil {
			if why := check(s); why != "" {
				w.add(ptr, "%s", why)
				return
			}
			continue
		}
		if !patterns[p].MatchString(s) {
			w.add(ptr, "%s", patternMessage(p))
			return
		}
	}
}

func patternMessage(p string) string {
	switch p {
	case "name":
		return "must start with a letter or digit and contain only letters, digits, '_', '.' and '-' (at most 63 characters)"
	case "gossipsource":
		return "must start with a letter or digit and contain only letters, digits, '_' and '-' (at most 40 characters)"
	case "uploadid", "sha256":
		return "must be 64 lower-case hex digits"
	case "boxid":
		return "must be 12 to 64 lower-case hex digits"
	case "sshuser":
		return "must be a valid Unix user name (lower-case, at most 32 characters)"
	case "username":
		return "must be a valid user or group name"
	case "abspath":
		return "must be an absolute path"
	case "octalmode":
		return "must be an octal mode such as 0440"
	case "guestpath":
		return "must be an absolute path (on a Windows machine also C:/dir or C:\\dir)"
	case "https":
		return "must be an https:// URL"
	case "envname":
		return "must be a valid environment variable name"
	case "incuskey":
		return "must be a valid Incus config key"
	case "parameter":
		return "must be a parameter name: lowercase letters, digits and underscores, beginning with a letter"
	case "boxname":
		return "must not contain '#', '@', whitespace or control characters"
	case "hostname":
		return "must be a valid host name"
	case "oneline":
		return "must be a single line"
	}
	return "must not contain control characters"
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (w *walker) walkStruct(m map[string]any, t reflect.Type, ptr string) {
	fields := structFields(t)
	known := make(map[string]bool, len(fields))
	for _, f := range fields {
		known[f.name] = true
	}
	for _, k := range sortedKeys(m) {
		if !known[k] {
			w.add(join(ptr, k), "unknown field %q", k)
		}
	}
	for _, f := range fields {
		v, present := m[f.name]
		if !present {
			if f.cons.required {
				w.add(join(ptr, f.name), "required")
			}
			continue
		}
		w.walk(v, f.typ, join(ptr, f.name), f.cons)
	}
}

func (w *walker) walkUnion(m map[string]any, t reflect.Type, ptr string) {
	disc, variants := reflect.New(t).Elem().Interface().(variantsProvider).variants()
	names := make([]string, 0, len(variants))
	for k := range variants {
		names = append(names, k)
	}
	sort.Strings(names)
	dp := join(ptr, disc)
	v, present := m[disc]
	if !present {
		w.add(dp, "required")
		return
	}
	s, ok := v.(string)
	if !ok {
		w.add(dp, "must be a string")
		return
	}
	proto, ok := variants[s]
	if !ok {
		w.add(dp, "must be one of: %s", strings.Join(names, ", "))
		return
	}
	w.walkStruct(m, reflect.TypeOf(proto), ptr)
}

// collector gathers cross-field problems.
type collector struct {
	errs FieldErrors
	opts SpecOptions
}

func (c *collector) addCode(ptr, code, format string, args ...any) {
	c.errs = append(c.errs, FieldError{Pointer: ptr, Code: code, Reason: fmt.Sprintf(format, args...)})
}

func (c *collector) add(ptr, format string, args ...any) {
	c.errs = append(c.errs, FieldError{Pointer: ptr, Reason: fmt.Sprintf(format, args...)})
}

type validator interface{ validate(c *collector) }

// MaxBodyDepth is generous for any real spec; it only stops pathological
// nesting from exhausting the stack in the walker.
const maxDepth = 64

func checkDepth(data []byte) bool {
	depth := 0
	inStr, esc := false, false
	for _, b := range data {
		switch {
		case inStr:
			switch {
			case esc:
				esc = false
			case b == '\\':
				esc = true
			case b == '"':
				inStr = false
			}
		case b == '"':
			inStr = true
		case b == '{' || b == '[':
			depth++
			if depth > maxDepth {
				return false
			}
		case b == '}' || b == ']':
			depth--
		}
	}
	return true
}

func decode(data []byte, v any, opts SpecOptions) FieldErrors {
	if len(bytes.TrimSpace(data)) == 0 {
		return FieldErrors{{Pointer: "", Reason: "request body is required"}}
	}
	if !checkDepth(data) {
		return FieldErrors{{Pointer: "", Reason: "JSON is nested too deeply"}}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return FieldErrors{{Pointer: "", Reason: "invalid JSON: " + err.Error()}}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return FieldErrors{{Pointer: "", Reason: "invalid JSON: unexpected data after the value"}}
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer {
		panic("api: decode needs a pointer")
	}
	w := &walker{}
	w.walk(tree, rv.Type().Elem(), "", &cons{})
	if err := json.Unmarshal(data, v); err != nil && len(w.errs) == 0 {
		// The walk accepted it, so this is a bug in the types, not the input.
		return FieldErrors{{Pointer: "", Reason: "invalid JSON: " + err.Error()}}
	}
	errs := w.errs
	if vv, ok := v.(validator); ok {
		c := &collector{opts: opts}
		vv.validate(c)
		for _, e := range c.errs {
			if !shadowed(e.Pointer, w.errs) {
				errs = append(errs, e)
			}
		}
	}
	return errs
}

func shadowed(ptr string, found FieldErrors) bool {
	for _, f := range found {
		if ptr == f.Pointer || strings.HasPrefix(ptr, f.Pointer+"/") {
			return true
		}
	}
	return false
}

// DecodeRequest strictly decodes a request body into v (a pointer to one of
// the request types), applies defaults and validates it. It returns every
// problem found.
func DecodeRequest(data []byte, v any) FieldErrors { return decode(data, v, SpecOptions{}) }

// HostPort is a host address and port.
type HostPort struct {
	IP   string
	Port int
}

// SpecOptions supplies what only the server knows.
type SpecOptions struct {
	// UploadExists reports whether an upload is stored. Nil skips the check.
	UploadExists func(UploadID) bool
	// ForwardAddress is the server's default host_ip for forwarded ports.
	ForwardAddress string
	// ReservedPorts are TCP listeners machines must not claim, such as the
	// web UI's.
	ReservedPorts []HostPort
	// ForceIsolation is the weakest isolation the daemon allows a machine (egress.force_isolation): a spec that says
	// less is refused, naming /egress/isolation. Empty or none: any.
	ForceIsolation Isolation
	// Egress carries what the daemon's configuration says about the ways out and the rules a spec may list. nil: the defaults
	// (proxy and none are allowed, and no cap).
	Egress *EgressOptions
}

// EgressOptions is the daemon's setting of the egress feature, as the validation of a spec needs it.
type EgressOptions struct {
	// Enabled: false allows no machine a way out (via other than none is refused, naming /egress/via).
	Enabled bool
	// AllowVia lists the ways out machines may have (empty: proxy and transparent).
	AllowVia []EgressVia
	// TransparentUnavailable is why this computer can't carry the transparent way out (the program that holds its firewall
	// rules is not there, or the kernel lacks a part), or empty when it can. It is the reason a spec that has `via: transparent`
	// (or that says nothing, for peers) is refused, naming /egress/via.
	TransparentUnavailable string
	// ForbidOpenPeers: the daemon's egress.allow_open_peers is false, so `peer_network: open` is refused, naming /egress/peer_network.
	ForbidOpenPeers bool
	// PeerFilterUnavailable is why this computer can't filter the ports of an isolated network (the program that holds its firewall rules
	// is not there, or the kernel lacks the ingress hook of nftables' netdev family), or empty when it can. It is the reason a spec of
	// isolation peers with peer_network filtered (the default) is refused, naming /egress/peer_network.
	PeerFilterUnavailable string
	// PeerRoutedUnavailable is why this computer can't route between the machines of an isolated network (everything PeerFilterUnavailable
	// says, the Incus server lacking the API extension instance_nic_bridged_port_isolation, the program that holds the firewall rules not
	// being able to switch forwarding on for the network's bridge), or empty when it can. It is the reason a spec of isolation peers with
	// peer_network routed is refused, naming /egress/peer_network.
	PeerRoutedUnavailable string
	// PeerPolicyKept says what the environment has between its machines (rules, a restricted mode) that only routed peers can hold, or is empty: a
	// spec that makes the environment's peers filtered or open is refused while it does, naming /egress/peer_network.
	PeerPolicyKept string
	// InspectUnavailable is why a rule with inspect: true can't be kept in the environment (it has no certs plugin turned on: the plugin keeps
	// the certificate authority that inspection needs), or empty when it can. It is the reason a rule that inspects is refused, naming /inspect.
	InspectUnavailable string
	// CheckRule judges an allow rule against the daemon's cap: it returns a code (egress_cap) and a reason, or "".
	CheckRule func(r EgressRuleSpec) (code, why string)
	// MaxRules is the most rules one machine's spec may list (0: 200).
	MaxRules int
}

// DecodeEnvironmentSpec strictly decodes and validates a spec.
func DecodeEnvironmentSpec(data []byte, opts SpecOptions) (*EnvironmentSpec, FieldErrors) {
	var s EnvironmentSpec
	if errs := decode(data, &s, opts); len(errs) > 0 {
		return nil, errs
	}
	return &s, nil
}

// ValidateSpec validates a spec built in Go by running it through the same
// strict decoder a server would use, so client and server cannot disagree.
func ValidateSpec(s EnvironmentSpec, opts SpecOptions) FieldErrors {
	data, err := json.Marshal(s)
	if err != nil {
		return FieldErrors{{Reason: err.Error()}}
	}
	_, errs := DecodeEnvironmentSpec(data, opts)
	return errs
}

// --- Cross-field checks ---------------------------------------------------

// ReservedIncusKey reports whether an incus_config key belongs to the daemon.
// The contract names raw.idmap and the limits, which the spec has fields for;
// the rest would undo what the daemon relies on (boot.autostart,
// migration.stateful) or are Incus's own bookkeeping (volatile.*, image.*).
func ReservedIncusKey(k string) bool {
	switch k {
	case "raw.idmap", "limits.cpu", "limits.memory", "boot.autostart", "migration.stateful":
		return true
	}
	return strings.HasPrefix(k, "user.wei.") || strings.HasPrefix(k, "volatile.") || strings.HasPrefix(k, "image.")
}

func (s *EnvironmentSpec) validate(c *collector) {
	if s.hasSyncedFolders() {
		// Folders need a project to be relative to and a user to own the
		// files; guessing either would put a machine's writes on the wrong
		// files.
		if s.ProjectPath == "" {
			c.add("/project_path", "required when a machine has synced_folders")
		}
		if s.ownerAbsent {
			c.add("/owner", "required when a machine has synced_folders")
		}
	}
	seenMachine := map[string]int{}
	primary := -1
	hostPorts := map[string]string{}
	privateIPs := map[string]string{}
	for i := range s.Machines {
		m := &s.Machines[i]
		mp := fmt.Sprintf("/machines/%d", i)
		key := strings.ToLower(string(m.Name))
		if IsFirstPartyPluginName(key) {
			c.add(mp+"/name", "%q is the name of a plugin the daemon ships (its service is %s.<zone> in the environment): pick another name for the machine", m.Name, key)
		}
		if IsGossipPseudoMachine(key) {
			c.add(mp+"/name", "%q is the name of a namespace of the environment's Gossip repository (the notes branch and the upstream's): pick another name for the machine", m.Name)
		}
		if j, dup := seenMachine[key]; dup {
			c.add(mp+"/name", "duplicate machine name %q (already used by /machines/%d)", m.Name, j)
		} else {
			seenMachine[key] = i
		}
		if m.Primary {
			if primary >= 0 {
				c.add(mp+"/primary", "only one machine may be primary (/machines/%d already is)", primary)
			} else {
				primary = i
			}
		}
		m.validate(c, mp, hostPorts, privateIPs)
	}
	s.validatePeerNetworks(c)
	s.validatePeerRules(c)
	s.validateVolumes(c)
	s.validatePlugins(c)
	for _, fe := range EnvironmentGossipErrors(s.Gossip) {
		c.add(fe.Pointer, "%s", fe.Reason)
	}
	for i, h := range s.HostSteps {
		if h.Machine != "" {
			if _, ok := seenMachine[strings.ToLower(string(h.Machine))]; !ok {
				c.add(fmt.Sprintf("/host_steps/%d/machine", i), "no machine named %q in this spec", h.Machine)
			}
		}
	}
}

func (m *MachineSpec) validate(c *collector, mp string, hostPorts, privateIPs map[string]string) {
	guestPorts := map[string]int{}
	for j, n := range m.Networks {
		np := fmt.Sprintf("%s/networks/%d", mp, j)
		switch {
		case n.Forwarded != nil:
			n.Forwarded.validate(c, np, m, guestPorts, hostPorts, mp)
		case n.Private != nil:
			n.Private.validate(c, np, privateIPs, mp)
		}
	}

	m.validateEgress(c, mp)
	m.validateSSHAgent(c, mp)
	m.validateIntrospection(c, mp)
	m.validateCertificates(c, mp)
	for _, fe := range GossipMountMachineErrors(m, mp) {
		c.add(fe.Pointer, "%s", fe.Reason)
	}
	for _, fe := range GossipSpecErrors(m, mp) {
		c.add(fe.Pointer, "%s", fe.Reason)
	}
	m.validateTailnet(c, mp)
	if len(m.Parameters) > MaxParameters {
		c.add(mp+"/parameters", "at most %d parameters", MaxParameters)
	}

	user := m.SSH.User
	if user == "" {
		user = DefaultSSHUser
	}
	guests := map[string]int{}
	for j, f := range m.SyncedFolders {
		fp := fmt.Sprintf("%s/synced_folders/%d", mp, j)
		// One guest user owns the files: a container maps a single host id to
		// a single guest id.
		if f.Owner != "" && f.Owner != user {
			c.add(fp+"/owner", "owner %q isn't supported; files are owned by the SSH user %q", f.Owner, user)
		}
		if f.Group != "" && f.Group != user {
			c.add(fp+"/group", "group %q isn't supported; files belong to the SSH user's group %q", f.Group, user)
		}
		g := path.Clean(string(f.Guest))
		if f.Guest == "" {
			continue
		}
		if g == "/" {
			c.add(fp+"/guest", "cannot mount over the root directory")
		}
		if k, dup := guests[g]; dup {
			c.add(fp+"/guest", "duplicate guest folder %q (already used by synced_folders/%d)", g, k)
		} else {
			guests[g] = j
		}
	}

	names := map[string]int{}
	for j, p := range m.Provisioners {
		pp := fmt.Sprintf("%s/provisioners/%d", mp, j)
		if n := string(p.Name()); n != "" {
			if k, dup := names[n]; dup {
				c.add(pp+"/name", "duplicate provisioner name %q (already used by provisioners/%d)", n, k)
			} else {
				names[n] = j
			}
		}
		switch {
		case p.Shell != nil:
			for k, name := range p.Shell.SensitiveEnv {
				if _, ok := p.Shell.Env[name]; !ok {
					c.add(fmt.Sprintf("%s/sensitive_env/%d", pp, k), "%q is not a key of env", name)
				}
			}
		case p.File != nil:
			c.checkUpload(pp+"/upload", p.File.Upload)
		case p.Ansible != nil:
			if p.Ansible.Upload != "" {
				c.checkUpload(pp+"/upload", p.Ansible.Upload)
			}
		}
	}

	m.validateIncusConfig(c, mp)
}

// validateEgress holds the rules of the egress object that need nothing but the spec and the daemon's setting.
func (m *MachineSpec) validateEgress(c *collector, mp string) {
	iso := m.EffectiveIsolation()
	eo := c.opts.Egress
	if e := m.Egress; e != nil {
		none := iso == IsolationNone
		if iso != IsolationPeers && e.PeerNetwork != "" {
			c.add(mp+"/egress/peer_network", "peer_network needs isolation peers: a machine with isolation %s has no network of peers", iso)
		}
		if none && e.Via != "" {
			c.add(mp+"/egress/via", "via needs isolation peers or alone: a machine that is not isolated has the host's network")
		}
		if none && len(e.Allow) > 0 {
			c.add(mp+"/egress/allow", "allow needs isolation peers or alone: a machine that is not isolated is not held back by rules")
		}
		if none && e.Ask != nil {
			c.add(mp+"/egress/ask", "ask needs isolation peers or alone")
		}
		if none && e.ProxyPort != 0 {
			c.add(mp+"/egress/proxy_port", "proxy_port needs isolation peers or alone")
		}
		if none && e.BytesPerSecond != 0 {
			c.add(mp+"/egress/bytes_per_second", "bytes_per_second needs isolation peers or alone: a machine that is not isolated has the host's network and no way out to limit")
		}
		if !none && e.BytesPerSecond != 0 && m.EffectiveVia() == EgressNone {
			c.add(mp+"/egress/bytes_per_second", "bytes_per_second limits what goes through the host, and via is none: nothing does")
		}
		if !none {
			c.validateVia(mp, m.EffectiveVia(), m.ViaIsDefault(), iso, eo)
		}
		if e.ProxyPort != 0 && e.Via == EgressNone {
			c.add(mp+"/egress/proxy_port", "proxy_port says nothing when via is none")
		}
		if e.ProxyPort != 0 && !none && m.EffectiveVia() == EgressTransparent {
			c.add(mp+"/egress/proxy_port", "proxy_port says nothing when via is transparent (the machine's programs need no proxy); set via to proxy if you want one")
		}
		if len(e.Allow) > 0 && e.Via == EgressNone {
			c.add(mp+"/egress/allow", "allow lists destinations the machine may reach, and via is none: nothing is reachable")
		}
		max := 200
		if eo != nil && eo.MaxRules > 0 {
			max = eo.MaxRules
		}
		if len(e.Allow) > max {
			c.add(mp+"/egress/allow", "at most %d rules", max)
		}
		for j, r := range e.Allow {
			c.validateEgressRule(fmt.Sprintf("%s/egress/allow/%d", mp, j), r, eo)
		}
	}
	if iso == IsolationPeers {
		c.validatePeerNetwork(mp, m.EffectivePeerNetwork(), m.Egress == nil || m.Egress.PeerNetwork == "", eo)
	}
	if iso != IsolationNone {
		for j, n := range m.Networks {
			if n.Private != nil {
				c.add(fmt.Sprintf("%s/networks/%d", mp, j), "a private_network can't be used with isolation %s: its bridge has an address on the host, which is a way to the host's services (forwarded ports are fine)", iso)
			}
		}
	}
	if f := c.opts.ForceIsolation; f.Rank() > 0 && m.Egress != nil && m.Egress.Isolation != "" && iso.Rank() < f.Rank() {
		c.addCode(mp+"/egress/isolation", CodeIsolationForced, "the daemon isolates every machine at least as %s (egress.force_isolation in its configuration); %s is weaker", f, iso)
	}
}

// validatePeerNetwork checks the level of the peers' network a machine has against what the daemon allows and this computer can do. A
// level the spec did not name (the default) is judged the same way, and the sentence says so, since the person did not ask for it.
func (c *collector) validatePeerNetwork(mp string, level PeerNetwork, isDefault bool, eo *EgressOptions) {
	field := mp + "/egress/peer_network"
	switch level {
	case PeerRouted:
		if eo != nil {
			// Routed peers are filtered peers with the segment taken away: what filtering needs is needed first.
			why := eo.PeerRoutedUnavailable
			if why == "" {
				why = eo.PeerFilterUnavailable
			}
			if why != "" {
				c.addCode(field, CodeEgressOff, "this computer cannot route between the machines of the isolated network: %s; use peer_network filtered (the default) where it can pin each machine's port, or open", why)
			}
		}
	case PeerOpen:
		if eo != nil && eo.ForbidOpenPeers {
			c.addCode(field, CodeEgressOff, "the daemon's configuration does not allow open peers (egress.allow_open_peers is false): use filtered")
		}
	case PeerFiltered:
		if eo != nil && eo.PeerFilterUnavailable != "" {
			where := ""
			if isDefault {
				where = " (it is the default of isolation peers: set `peer_network` to say another)"
			}
			c.addCode(field, CodeEgressOff, "this computer cannot filter the ports of the isolated network: %s; use isolation alone, or peer_network open and accept that the machines can spoof each other%s", eo.PeerFilterUnavailable, where)
		}
	}
}

// validatePeerNetworks refuses an environment whose machines have different levels: they share one network, and a machine that is
// not filtered can poison and read all the others.
func (s *EnvironmentSpec) validatePeerNetworks(c *collector) {
	// Rules between the machines (or a restricted mode) are the host's, on routed peers only: a spec of which no machine is routed any more is refused
	// while the environment has them, naming the first machine's level, and says what to do first.
	if eo := c.opts.Egress; eo != nil && eo.PeerPolicyKept != "" && len(s.Machines) > 0 {
		routed := false
		for i := range s.Machines {
			routed = routed || s.Machines[i].EffectivePeerNetwork() == PeerRouted
		}
		if !routed {
			field := "/machines/0/egress/peer_network"
			if s.Machines[0].EffectiveIsolation() != IsolationPeers {
				field = "/machines/0/egress/isolation"
			}
			c.addCode(field, CodePeerNetworkNotRouted, "%s", eo.PeerPolicyKept)
		}
	}
	first, firstName := PeerNetwork(""), ""
	for i := range s.Machines {
		m := &s.Machines[i]
		lv := m.EffectivePeerNetwork()
		switch {
		case lv == "":
		case first == "":
			first, firstName = lv, string(m.Name)
		case lv != first:
			c.add(fmt.Sprintf("/machines/%d/egress/peer_network", i), "the machines of an environment share one network and so have one level: %s has %s and %s has %s", firstName, first, m.Name, lv)
		}
	}
}

// validatePeerRules checks what a project says about the rules between its machines (egress.peer_default and egress.peer_rules of each machine): they are the host's, on
// routed peers only (refused naming the field otherwise, with the code peer_network_not_routed), between machines of the spec that are on the isolated network,
// and a peer_default that every machine says alike (they share the network, as they share peer_network). Allow rules need peer_default deny: in an environment that is open they
// would allow what is allowed, and the sentence says so.
func (s *EnvironmentSpec) validatePeerRules(c *collector) {
	names := map[string]bool{}
	var known []string
	for i := range s.Machines {
		if s.Machines[i].EffectiveIsolation() == IsolationPeers {
			names[string(s.Machines[i].Name)] = true
			known = append(known, string(s.Machines[i].Name))
		}
	}
	envDeny := false
	for i := range s.Machines {
		if e := s.Machines[i].Egress; e != nil && e.PeerDefault == PeerDefaultDeny {
			envDeny = true
		}
	}
	for i := range s.Machines {
		m := &s.Machines[i]
		e := m.Egress
		if e == nil || (len(e.PeerRules) == 0 && e.PeerDefault == "") {
			continue
		}
		mp := fmt.Sprintf("/machines/%d/egress", i)
		routed := m.EffectivePeerNetwork() == PeerRouted
		if len(e.PeerRules) > 0 && !routed {
			c.addCode(mp+"/peer_rules", CodePeerNetworkNotRouted, "rules between machines need isolation peers with peer_network routed: on filtered or open peers the machines share one segment and the host sees none of their traffic (this machine has %s)", peerLevelWords(m))
			continue
		}
		if e.PeerDefault == PeerDefaultDeny && !routed {
			c.addCode(mp+"/peer_default", CodePeerNetworkNotRouted, "peer_default deny needs isolation peers with peer_network routed: on filtered or open peers the machines share one segment and the host sees none of their traffic (this machine has %s)", peerLevelWords(m))
			continue
		}
		for j, r := range e.PeerRules {
			rp := fmt.Sprintf("%s/peer_rules/%d", mp, j)
			for _, side := range []struct{ field, name string }{{"from", r.From}, {"to", r.To}} {
				if side.name != PeerAnyMachine && !names[side.name] {
					c.add(rp+"/"+side.field, "%q is not a machine of this environment with isolation peers (it has: %s): a rule is for the machines' names, or * for every one", side.name, strings.Join(known, ", "))
				}
			}
			if r.From == r.To && r.From != PeerAnyMachine {
				c.add(rp+"/to", "a machine does not route to itself: name another machine, or *")
			}
			switch r.Proto {
			case PeerProtoICMP, PeerProtoAny:
				if len(r.Ports) > 0 {
					c.add(rp+"/ports", "ports go with tcp or udp: icmp has none, and any is every protocol and every port")
				}
			}
			for k, p := range r.Ports {
				if p.To != 0 && p.To < p.From {
					c.add(fmt.Sprintf("%s/ports/%d/to", rp, k), "the range %d-%d runs backwards", p.From, p.To)
				}
			}
			if r.Action != PeerActionDeny && !envDeny {
				c.add(mp+"/peer_default", "an allow rule between machines needs peer_default deny: otherwise every machine may reach every other already and the rule allows what is allowed (set peer_default: deny on every machine of the environment)")
				break
			}
		}
	}
	if envDeny {
		// A machine that says nothing is a machine that says allow: the others say deny.
		for i := range s.Machines {
			m := &s.Machines[i]
			if m.EffectiveIsolation() != IsolationPeers || m.EffectivePeerNetwork() != PeerRouted {
				continue
			}
			if m.Egress == nil || m.Egress.PeerDefault != PeerDefaultDeny {
				c.add(fmt.Sprintf("/machines/%d/egress/peer_default", i), "the machines of an environment share one network and so one peer_default: another machine says deny and %s does not (set it on every machine of the environment)", m.Name)
				break
			}
		}
	}
}

func peerLevelWords(m *MachineSpec) string {
	if lv := m.EffectivePeerNetwork(); lv != "" {
		return "peer_network " + string(lv)
	}
	return "isolation " + string(m.EffectiveIsolation())
}

// validateVia checks the way out a machine has against what the isolation can carry and the daemon allows. A way out that the
// spec did not name (the default of the isolation) is judged the same way, and the sentence says so, since the person did not
// ask for it; when the daemon has the feature off, the default is simply none.
func (c *collector) validateVia(mp string, via EgressVia, isDefault bool, iso Isolation, eo *EgressOptions) {
	field := mp + "/egress/via"
	if via == EgressNone {
		return
	}
	if isDefault && eo != nil && !eo.Enabled {
		return
	}
	where := ""
	if isDefault {
		where = fmt.Sprintf(" (it is the default of isolation %s: set `via` to say another)", iso)
	}
	if via == EgressTransparent && iso != IsolationPeers {
		c.add(field, "transparent needs isolation peers: a machine with isolation %s has no network card to carry it; use proxy%s", iso, where)
		return
	}
	if eo == nil {
		return
	}
	allowed := eo.AllowVia
	if len(allowed) == 0 {
		allowed = []EgressVia{EgressProxy, EgressTransparent}
	}
	if !eo.Enabled || !slices.Contains(allowed, via) {
		c.addCode(field, CodeEgressOff, "the daemon's configuration does not allow the way out %s (egress.enabled and egress.allow_via)%s", via, where)
		return
	}
	if via == EgressTransparent && eo.TransparentUnavailable != "" {
		c.addCode(field, CodeEgressOff, "the transparent way out is not available on this computer: %s; use via proxy or none%s", eo.TransparentUnavailable, where)
	}
}

// validateEgressRule checks one rule of a spec: the grammar, what is never reachable, the combinations of fields, and the
// daemon's cap.
func (c *collector) validateEgressRule(rp string, r EgressRuleSpec, eo *EgressOptions) {
	p, err := dest.ParsePattern(r.Host)
	if err != nil {
		c.add(rp+"/host", "%q is not a name, *.name, **.name, an address, a CIDR or *: %v", r.Host, err)
		return
	}
	action := r.Action
	if action == "" {
		action = "allow"
	}
	if action == "allow" {
		switch p.Kind {
		case dest.KindAddr, dest.KindCIDR:
			if why := dest.StaticPrefix(p.Prefix); why != "" {
				c.addCode(rp+"/host", CodeEgressRefusedDestination, "%s is %s: it can never be reached, whatever a rule says", p, why)
			}
		}
	}
	if r.Protocol == "tls" || r.Protocol == "ssh" {
		if (len(r.Methods) > 0 || len(r.PathPrefixes) > 0) && !(r.Inspect && r.Protocol == "tls") {
			c.add(rp+"/methods", "methods and path_prefixes are for protocol http (plain HTTP) or for inspect: true (HTTPS): the host can read nothing else")
		}
	}
	if action != "allow" && (len(r.Methods) > 0 || len(r.PathPrefixes) > 0) {
		c.add(rp+"/methods", "methods and path_prefixes restrict what a rule allows; a deny rule has none")
	}
	if r.ECH == "allow" && r.Protocol != "" && r.Protocol != "tls" {
		c.add(rp+"/ech", "ech allow only means something for protocol tls")
	}
	if f, why := r.CheckInspect(); f != "" {
		c.add(rp+"/"+f, "%s", why)
	} else if r.Inspect && action == "allow" && eo != nil && eo.InspectUnavailable != "" {
		c.addCode(rp+"/inspect", CodePluginOff, "%s", eo.InspectUnavailable)
	}
	for k, mth := range r.Methods {
		if mth == "" || strings.ToUpper(mth) != mth || strings.Trim(mth, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			c.add(fmt.Sprintf("%s/methods/%d", rp, k), "must be an HTTP method in capital letters")
		}
	}
	for k, pp := range r.PathPrefixes {
		if !dest.ValidPathPrefix(pp) {
			c.add(fmt.Sprintf("%s/path_prefixes/%d", rp, k), "must be a path that starts with / and has no .. segment, %%2e, %%2f, backslash or control character")
		}
	}
	n := 0
	if r.During != "" {
		n++
	}
	if r.ExpiresIn != 0 {
		n++
	}
	if r.UntilStop {
		n++
	}
	if n > 1 {
		c.add(rp+"/during", "during, expires_in and until_stop are three ways to end a rule: use one")
	}
	if len(r.Ports) > 64 {
		c.add(rp+"/ports", "at most 64 ports")
	}
	if action == "allow" && eo != nil && eo.CheckRule != nil {
		if code, why := eo.CheckRule(r); code != "" {
			c.addCode(rp+"/host", code, "%s", why)
		}
	}
}

func (c *collector) checkUpload(ptr string, id UploadID) {
	if c.opts.UploadExists != nil && id != "" && !c.opts.UploadExists(id) {
		c.add(ptr, "no such upload; send it with POST /uploads first")
	}
}

func (f *ForwardedPort) validate(c *collector, np string, m *MachineSpec, guestPorts map[string]int, hostPorts map[string]string, mp string) {
	proto := f.Protocol
	if proto == "" {
		proto = ProtocolTCP
	}
	if m.Type == MachineVM && proto == ProtocolUDP {
		c.add(np+"/protocol", "virtual machines support tcp forwarding only")
	}
	if f.HostIP != "" {
		if _, err := netip.ParseAddr(f.HostIP); err != nil {
			c.add(np+"/host_ip", "must be an IP address")
		}
	}
	gk := fmt.Sprintf("%s/%d", proto, f.Guest)
	if k, dup := guestPorts[gk]; dup {
		c.add(np+"/guest", "duplicate guest port %d/%s (already forwarded by networks/%d)", f.Guest, proto, k)
	} else {
		guestPorts[gk] = netIndex(np)
	}

	ip := f.HostIP
	if ip == "" {
		ip = c.opts.ForwardAddress
	}
	hk := fmt.Sprintf("%s/%s/%d", proto, ip, f.Host)
	if other, dup := hostPorts[hk]; dup && !f.AutoCorrect {
		c.add(np+"/host", "host port %d/%s is already forwarded by %s", f.Host, proto, other)
	} else if !dup {
		hostPorts[hk] = np
	}
	if proto == ProtocolTCP {
		for _, r := range c.opts.ReservedPorts {
			if r.Port == f.Host && addrOverlap(ip, r.IP) {
				c.add(np+"/host", "port %d is reserved for the web UI or the Incus API", f.Host)
			}
		}
	}
}

func netIndex(np string) int {
	i := strings.LastIndex(np, "/")
	n, _ := strconv.Atoi(np[i+1:])
	return n
}

// addrOverlap reports whether two listen addresses could collide.
func addrOverlap(a, b string) bool {
	if a == b {
		return true
	}
	pa, ea := netip.ParseAddr(a)
	pb, eb := netip.ParseAddr(b)
	if ea != nil || eb != nil {
		return a == "" || b == ""
	}
	return pa.IsUnspecified() || pb.IsUnspecified()
}

// dhcpSubnet is where private networks without an address live: Vagrant's
// range, shared by all of them.
const dhcpSubnet = "172.28.128.0"

// checkSubnet refuses a subnet that overlaps, without being equal to, one
// another private network of the spec uses: they would be two bridges
// routing the same addresses.
func checkSubnet(c *collector, np string, prefix netip.Prefix, privateIPs map[string]string) {
	for k, other := range privateIPs {
		rest, ok := strings.CutPrefix(k, "net:")
		if !ok {
			continue
		}
		o, err := netip.ParsePrefix(rest)
		if err == nil && o != prefix && o.Overlaps(prefix) {
			c.add(np+"/prefix_length", "subnet %s overlaps %s used by %s; use the same prefix length or separate subnets", prefix, o, other)
			return
		}
	}
	privateIPs["net:"+prefix.String()] = np
}

func (p *PrivateNetwork) validate(c *collector, np string, privateIPs map[string]string, mp string) {
	if p.IP == "" {
		bits := p.PrefixLength
		if bits == 0 {
			bits = DefaultPrefixLength
		}
		if bits >= 8 && bits <= 30 {
			checkSubnet(c, np, netip.PrefixFrom(netip.MustParseAddr(dhcpSubnet), bits).Masked(), privateIPs)
		}
		return
	}
	ip := p.IP
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() {
		c.add(np+"/ip", "must be an IPv4 address such as 192.168.56.10")
		return
	}
	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() || addr.IsLinkLocalUnicast() {
		c.add(np+"/ip", "%s is not a usable host address", ip)
		return
	}
	bits := p.PrefixLength
	if bits == 0 {
		bits = DefaultPrefixLength
	}
	if bits < 8 || bits > 30 {
		return // reported by the range check
	}
	prefix := netip.PrefixFrom(addr, bits).Masked()
	checkSubnet(c, np, prefix, privateIPs)
	switch {
	case addr == prefix.Addr():
		c.add(np+"/ip", "%s is the network address of %s", ip, prefix)
	case addr == lastAddr(prefix):
		c.add(np+"/ip", "%s is the broadcast address of %s", ip, prefix)
	}
	if other, dup := privateIPs[ip]; dup {
		c.add(np+"/ip", "address %s is already used by %s", ip, other)
	} else {
		privateIPs[ip] = np
	}
}

func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	host := uint32(1)<<(32-p.Bits()) - 1
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= host
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

func (s *EnvironmentSpec) hasSyncedFolders() bool {
	for i := range s.Machines {
		if len(s.Machines[i].SyncedFolders) > 0 {
			return true
		}
	}
	return false
}

// validate checks a launch the way its spec would be checked, and reports the
// problems against the launch's own fields.
func (l *BoxLaunch) validate(c *collector) {
	spec := l.LaunchSpec(Box{Name: "box", Type: MachineContainer})
	sub := &collector{opts: c.opts}
	spec.validate(sub)
	for _, e := range sub.errs {
		c.add(LaunchPointer(e.Pointer), "%s", e.Reason)
	}
	seen := map[string]bool{}
	for i, p := range l.Plugins {
		at := fmt.Sprintf("/plugins/%d", i)
		if seen[p.Name] {
			c.add(at+"/name", "is listed twice")
		}
		seen[p.Name] = true
		if p.Machines == nil {
			continue
		}
		for _, e := range p.Machines.Validate(at + "/machines") {
			c.add(e.Pointer, "%s", e.Reason)
		}
		// The launch makes one machine, named like the environment: a scope that names another could never hold.
		for j, n := range p.Machines.Names {
			if n != string(l.Name) {
				c.add(fmt.Sprintf("%s/machines/names/%d", at, j), "is not a machine of this launch: it makes one machine, named %s", l.Name)
			}
		}
	}
}

// validate checks the machine the way a launch's is checked (the pointers are the same fields), and the list of plugins.
func (a *MachineAdd) validate(c *collector) {
	l := a.Launch()
	l.validate(c)
	seen := map[string]bool{}
	for i, n := range a.PluginMachines {
		if seen[n] {
			c.add(fmt.Sprintf("/plugin_machines/%d", i), "%s is listed twice", n)
		}
		seen[n] = true
	}
}

// DecodeMachineAdd strictly decodes and validates a request to add a machine. opts is as for DecodeBoxLaunch.
func DecodeMachineAdd(data []byte, opts SpecOptions) (*MachineAdd, FieldErrors) {
	var a MachineAdd
	if errs := decode(data, &a, opts); len(errs) > 0 {
		return nil, errs
	}
	return &a, nil
}

// LaunchPointer maps a pointer into the spec a launch makes (LaunchSpec) back
// to the launch request's own field, for problems found in the spec.
func LaunchPointer(p string) string {
	p = strings.TrimPrefix(p, "/machines/0")
	p = strings.Replace(p, "/ssh/agent", "/ssh_agent", 1)
	p = strings.Replace(p, "/ssh/forward_agent", "/forward_agent", 1)
	return strings.Replace(p, "/networks/", "/forwarded_ports/", 1)
}

// DecodeBoxLaunch strictly decodes and validates a launch request. opts carries
// the server's default host address and reserved ports, as for a spec.
func DecodeBoxLaunch(data []byte, opts SpecOptions) (*BoxLaunch, FieldErrors) {
	var l BoxLaunch
	if errs := decode(data, &l, opts); len(errs) > 0 {
		return nil, errs
	}
	return &l, nil
}

func (r *ScreenRequest) validate(c *collector) {
	switch r.Kind {
	case ScreenConsole:
		if r.Locale != "" {
			c.add("/locale", "applies to a desktop only: a console shows what the virtual machine draws")
		}
		if r.Keymap != "" {
			c.add("/keymap", "applies to a desktop only: a console's keyboard is the virtual machine's own")
		}
	}
	if (r.Width == 0) != (r.Height == 0) {
		c.add("/height", "give width and height together")
	}
	if r.Keymap != "" && r.Kind != ScreenConsole {
		if err := kblayouts.Validate("keymap", r.Keymap); err != nil {
			c.add("/keymap", "%s", keymapReason(r.Keymap))
		}
	}
}

func (r *DesktopKeymapRequest) validate(c *collector) {
	if r.Keymap != "" {
		if err := kblayouts.Validate("keymap", r.Keymap); err != nil {
			c.add("/keymap", "%s", keymapReason(r.Keymap))
		}
	}
}

func keymapReason(id string) string {
	return fmt.Sprintf("%q is not a keyboard layout: use xkb's name, such as \"de\" or \"de(nodeadkeys)\" (GET /keyboard-layouts lists them)", cleanText(id, 64))
}

func cleanText(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

func (r *MCPTokenRequest) validate(c *collector) {
	all := false
	for i, e := range r.Environments {
		if e == AllEnvironments {
			all = true
			continue
		}
		if !ValidName(e) {
			c.add("/environments/"+strconv.Itoa(i), "not a valid environment name (or * for all)")
		}
	}
	if all && len(r.Environments) > 1 {
		c.add("/environments", `"*" stands for every environment: give it alone`)
	}
}

func (l *DesktopLaunch) validate(c *collector) {
	if len(l.Command) > 64 {
		c.add("/command", "at most 64 arguments")
	}
	switch {
	case l.App != "" && len(l.Command) > 0:
		c.add("/command", "give app or command, not both")
	case l.App == "" && len(l.Command) == 0:
		c.add("/app", "give app or command")
	}
}

func (b *BoxAdd) validate(c *collector) {
	if b.URL != "" && b.Upload != "" {
		c.add("/upload", "give at most one of url and upload")
	}
	if b.URL != "" {
		if u, err := url.Parse(b.URL); err != nil || u.Host == "" {
			c.add("/url", "must be a valid https:// URL")
		}
	}
	for _, e := range CheckSuggestedPlugins("/suggested_plugins", b.SuggestedPlugins) {
		c.add(e.Pointer, "%s", e.Reason)
	}
}

func (r *PackageRequest) validate(c *collector) {
	if r.Live && r.StopFirst {
		c.add("/stop_first", "give live or stop_first, not both: live copies the machine while it runs, stop_first halts it first")
	}
	for _, e := range CheckSuggestedPlugins("/suggested_plugins", r.SuggestedPlugins) {
		c.add(e.Pointer, "%s", e.Reason)
	}
}

func (b *BoxSuggestedPlugins) validate(c *collector) {
	for _, e := range CheckSuggestedPlugins("/suggested_plugins", b.SuggestedPlugins) {
		c.add(e.Pointer, "%s", e.Reason)
	}
}

// --- Redaction ------------------------------------------------------------

// RedactedValue replaces sensitive values in spec reads.
const RedactedValue = "***"

// Redacted returns a copy with the values of every variable listed in a shell
// provisioner's sensitive_env replaced. It never modifies the receiver, which
// may be the stored spec.
func (s EnvironmentSpec) Redacted() EnvironmentSpec {
	out := s
	out.Machines = make([]MachineSpec, len(s.Machines))
	for i, m := range s.Machines {
		m.Provisioners = slices.Clone(m.Provisioners)
		for j, p := range m.Provisioners {
			if p.Shell == nil || len(p.Shell.SensitiveEnv) == 0 {
				continue
			}
			sh := *p.Shell
			sh.Env = maps.Clone(sh.Env)
			for _, name := range sh.SensitiveEnv {
				if _, ok := sh.Env[name]; ok {
					sh.Env[name] = RedactedValue
				}
			}
			m.Provisioners[j] = ProvisionerSpec{Shell: &sh}
		}
		if _, ok := m.Parameters[ParameterPassword]; ok {
			m.Parameters = maps.Clone(m.Parameters)
			m.Parameters[ParameterPassword] = RedactedValue
		}
		out.Machines[i] = m
	}
	return out
}

// ValidateEgressRuleSpec checks one rule that does not come with a spec (the rule of a decision), as the rules of a spec are: the
// pointers are those of the rule itself ("/host").
func ValidateEgressRuleSpec(r EgressRuleSpec, eo *EgressOptions) FieldErrors {
	c := &collector{opts: SpecOptions{Egress: eo}}
	c.validateEgressRule("", r, eo)
	return c.errs
}

var sshFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// validateSSHAgent holds the rules of the ssh.agent object that need nothing but the spec. What a host entry resolves to is the
// daemon's to say (it needs known_hosts files), when the policy is applied.
func (m *MachineSpec) validateSSHAgent(c *collector, mp string) {
	a := m.SSH.Agent
	if a == nil {
		return
	}
	if !m.SSH.ForwardAgent {
		c.add(mp+"/ssh/agent", "applies to forwarded agents only: set ssh.forward_agent")
	}
	if len(a.Keys) > 256 {
		c.add(mp+"/ssh/agent/keys", "at most 256 keys")
	}
	for i, k := range a.Keys {
		if !sshFingerprint.MatchString(k) {
			c.add(fmt.Sprintf("%s/ssh/agent/keys/%d", mp, i), "%q is not a SHA256 fingerprint (SHA256: and 43 characters, as `ssh-keygen -l` prints it)", k)
		}
	}
	if len(a.Hosts) > 128 {
		c.add(mp+"/ssh/agent/hosts", "at most 128 entries")
	}
	for i, h := range a.Hosts {
		if f := strings.Fields(h); len(f) == 0 || len(f) > 4 {
			c.add(fmt.Sprintf("%s/ssh/agent/hosts/%d", mp, i), "%q is not a host entry: write a name, `name SHA256:...` or `name key-type base64-key`", h)
		}
	}
}
