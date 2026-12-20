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
	"name":     regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`),
	"uploadid": regexp.MustCompile(`^[0-9a-f]{64}$`),
	"sha256":   regexp.MustCompile(`^[0-9a-f]{64}$`),
	"boxid":    regexp.MustCompile(`^[0-9a-f]{12,64}$`),
	"sshuser":  regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`),
	"username": regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`),
	"abspath":  regexp.MustCompile(`^/[^\x00]*$`),
	// A path inside a machine: "/x", or on a Windows machine "C:/x" or "C:\x".
	"guestpath": regexp.MustCompile(`^(/|[A-Za-z]:[\\/])[^\x00]*$`),
	"https":     regexp.MustCompile(`^https://[^\s\x00-\x1f\x7f]+$`),
	"envname":   regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`),
	"incuskey":  regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`),
	"boxname":   regexp.MustCompile(`^[^#@\x00-\x20\x7f]+$`),
	"locale":    regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`),
	"printable": regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`),
	"oneline":   regexp.MustCompile(`^[^\x00-\x08\x0a-\x1f\x7f]+$`),
	"hostname": regexp.MustCompile(
		`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`),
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
}

type cons struct {
	required       bool
	min, max       *int64
	minlen, maxlen *int
	minitems       *int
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
		case "pattern":
			if _, ok := patterns[v]; !ok {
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
	case "guestpath":
		return "must be an absolute path (on a Windows machine also C:/dir or C:\\dir)"
	case "https":
		return "must be an https:// URL"
	case "envname":
		return "must be a valid environment variable name"
	case "incuskey":
		return "must be a valid Incus config key"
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
	// user.provision. is the prefix the keys had before the product was called wei: instances made then
	// still carry them, so a spec may not set them either.
	return strings.HasPrefix(k, "user.wei.") || strings.HasPrefix(k, "user.provision.") || strings.HasPrefix(k, "volatile.") || strings.HasPrefix(k, "image.")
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

	for _, k := range slices.Sorted(maps.Keys(m.IncusConfig)) {
		if ReservedIncusKey(k) {
			c.add(mp+"/incus_config/"+esc(k), "%q is managed by the daemon and can't be set", k)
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
}

// LaunchPointer maps a pointer into the spec a launch makes (LaunchSpec) back
// to the launch request's own field, for problems found in the spec.
func LaunchPointer(p string) string {
	p = strings.TrimPrefix(p, "/machines/0")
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
		out.Machines[i] = m
	}
	return out
}
