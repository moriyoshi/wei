package manifest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

// MCPTool says that an http endpoint is also a tool of a machine's MCP endpoint (internal/introspect): an AI agent in a machine that a person has
// granted the tool calls the endpoint through the daemon, as the caller kind `mcp` (.agents/docs/design/gossip.md, "The guest agent's MCP endpoint").
// Only a plugin of the daemon's own may have one (a third party's answer would go into an AI agent's context: thirdparty.go refuses it).
//
// The tool's arguments are the endpoint's request: for a GET each is a query parameter, for a POST the body is the JSON object of them. The schema
// is a small subset of JSON Schema that the daemon checks itself: an object whose properties are string, integer or boolean (a string may have
// maxLength and enum, an integer minimum and maximum), with `required`, and no property the schema does not list. The arguments `environment` and
// `machine` are the daemon's to fix: the table of grantable tools says how each tool takes a machine (a `machine` property is the machine whose data
// the tool reads, which a grant of a narrow scope fixes or limits; `environment` is never listed, the daemon always says it).
type MCPTool struct {
	// Name is the tool's name: lower case words with underscores, as `gossip_status`. The table of grantable tools (internal/introspect/catalog) must have
	// a row of that name, and a test fails for a tool without one.
	Name string `json:"name"`
	// Description is what the model reads. It says what the tool returns and that what it returns is untrusted data.
	Description string `json:"description"`
	// Input is the schema of the arguments, as JSON.
	Input json.RawMessage `json:"input"`
}

var mcpToolName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+){1,4}$`)

// MCP limits.
const (
	MaxMCPDescription = 1200
	MaxMCPInput       = 8 << 10
	MaxMCPProperties  = 12
)

// MCPProp is one argument of a tool, as the schema says it.
type MCPProp struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Minimum     *int64   `json:"minimum,omitempty"`
	Maximum     *int64   `json:"maximum,omitempty"`
}

// MCPSchema is the arguments' schema, decoded.
type MCPSchema struct {
	Type                 string             `json:"type"`
	Properties           map[string]MCPProp `json:"properties"`
	Required             []string           `json:"required,omitempty"`
	AdditionalProperties *bool              `json:"additionalProperties,omitempty"`
}

// Schema decodes the tool's input schema; Validate has checked it.
func (t MCPTool) Schema() (MCPSchema, error) {
	var s MCPSchema
	dec := json.NewDecoder(strings.NewReader(string(t.Input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("the input schema is not the subset the daemon checks: %w", err)
	}
	if dec.More() {
		return s, fmt.Errorf("the input schema is more than one value")
	}
	return s, nil
}

// Validate says what is wrong with a tool declaration.
func (t MCPTool) Validate() error {
	if len(t.Name) > 48 || !mcpToolName.MatchString(t.Name) {
		return fmt.Errorf("name: %q is not lower-case words joined by underscores (at most 48 characters)", t.Name)
	}
	if t.Description == "" || len(t.Description) > MaxMCPDescription {
		return fmt.Errorf("description: says nothing, or is longer than %d bytes", MaxMCPDescription)
	}
	if len(t.Input) == 0 || len(t.Input) > MaxMCPInput {
		return fmt.Errorf("input: missing, or longer than %d bytes", MaxMCPInput)
	}
	s, err := t.Schema()
	if err != nil {
		return fmt.Errorf("input: %w", err)
	}
	if s.Type != "object" {
		return fmt.Errorf("input/type: %q is not object", s.Type)
	}
	if s.AdditionalProperties == nil || *s.AdditionalProperties {
		return fmt.Errorf("input/additionalProperties: must be false (a tool takes no argument it does not list)")
	}
	if len(s.Properties) > MaxMCPProperties {
		return fmt.Errorf("input/properties: more than %d", MaxMCPProperties)
	}
	for k, p := range s.Properties {
		if !mcpToolName.MatchString("a_" + k) {
			return fmt.Errorf("input/properties/%s: not a name of lower-case words joined by underscores", k)
		}
		switch p.Type {
		case "string":
			if p.MaxLength == nil || *p.MaxLength < 1 || *p.MaxLength > 4096 {
				return fmt.Errorf("input/properties/%s/maxLength: a string has one, from 1 to 4096", k)
			}
			if p.Minimum != nil || p.Maximum != nil {
				return fmt.Errorf("input/properties/%s: minimum and maximum are for an integer", k)
			}
		case "integer":
			if p.Minimum == nil || p.Maximum == nil || *p.Minimum > *p.Maximum {
				return fmt.Errorf("input/properties/%s: an integer has a minimum and a maximum", k)
			}
			if p.MaxLength != nil || len(p.Enum) > 0 {
				return fmt.Errorf("input/properties/%s: maxLength and enum are for a string", k)
			}
		case "boolean":
			if p.MaxLength != nil || len(p.Enum) > 0 || p.Minimum != nil || p.Maximum != nil {
				return fmt.Errorf("input/properties/%s: a boolean has no limits", k)
			}
		default:
			return fmt.Errorf("input/properties/%s/type: %q is not string, integer or boolean", k, p.Type)
		}
	}
	for _, r := range s.Required {
		if _, ok := s.Properties[r]; !ok {
			return fmt.Errorf("input/required: %q is not a property", r)
		}
	}
	return nil
}

// checkMCP checks the endpoint's tool declaration.
func (e Endpoint) checkMCP(at string, names map[string]string) error {
	if e.MCP == nil {
		return nil
	}
	if !slices.Contains(e.Callers, api.PluginCallerMCP) {
		return fmt.Errorf("%s/mcp: a tool is called by AI agents: the endpoint's callers must list mcp", at)
	}
	if e.Kind != api.PluginEndpointHTTP {
		return fmt.Errorf("%s/mcp: only an http endpoint can be a tool", at)
	}
	if err := e.MCP.Validate(); err != nil {
		return fmt.Errorf("%s/mcp/%w", at, err)
	}
	if other, dup := names[e.MCP.Name]; dup {
		return fmt.Errorf("%s/mcp/name: %q is the tool of %s", at, e.MCP.Name, other)
	}
	names[e.MCP.Name] = e.Name
	return nil
}

// ToolRequest is the call of an endpoint that a tool's arguments make: its method, its path with the query, and its body.
type ToolRequest struct {
	Method, Path string
	Body         []byte
}

// BuildRequest checks a tool call's arguments against the tool's schema and makes the request of the endpoint. The daemon's arguments (`environment`) are
// dropped; any other key the schema does not list, a value of another type, one over its bound, a string with a control character, an enum's
// other word or a missing required argument is an error that names the argument. A GET sends the arguments as its query, a POST as a JSON object.
func (e Endpoint) BuildRequest(args map[string]any) (ToolRequest, error) {
	if e.MCP == nil {
		return ToolRequest{}, fmt.Errorf("the endpoint %s is not a tool", e.Name)
	}
	s, err := e.MCP.Schema()
	if err != nil {
		return ToolRequest{}, err
	}
	out := map[string]any{}
	for k, v := range args {
		if k == "environment" {
			continue
		}
		p, ok := s.Properties[k]
		if !ok {
			return ToolRequest{}, fmt.Errorf("%s: this tool has no such argument", ClipText(k))
		}
		cv, err := p.check(k, v)
		if err != nil {
			return ToolRequest{}, err
		}
		out[k] = cv
	}
	for _, r := range s.Required {
		if _, ok := out[r]; !ok {
			return ToolRequest{}, fmt.Errorf("%s: this tool needs it", r)
		}
	}
	req := ToolRequest{Method: e.Methods[0], Path: e.Path}
	if req.Method == "GET" {
		q := url.Values{}
		for k, v := range out {
			q.Set(k, fmt.Sprint(v))
		}
		if len(q) > 0 {
			req.Path += "?" + q.Encode()
		}
		return req, nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ToolRequest{}, err
	}
	req.Body = b
	return req, nil
}

// check judges one argument's value and returns it as a Go value of the property's type.
func (p MCPProp) check(name string, v any) (any, error) {
	switch p.Type {
	case "string":
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s: must be a string", name)
		}
		if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, fmt.Errorf("%s: must be text with no control character", name)
		}
		if p.MaxLength != nil && len(s) > *p.MaxLength {
			return nil, fmt.Errorf("%s: longer than %d bytes", name, *p.MaxLength)
		}
		if len(p.Enum) > 0 && !slices.Contains(p.Enum, s) {
			return nil, fmt.Errorf("%s: must be one of %s", name, strings.Join(p.Enum, ", "))
		}
		return s, nil
	case "integer":
		var n int64
		switch x := v.(type) {
		case json.Number:
			i, err := x.Int64()
			if err != nil {
				return nil, fmt.Errorf("%s: must be an integer", name)
			}
			n = i
		case float64:
			if x != float64(int64(x)) {
				return nil, fmt.Errorf("%s: must be an integer", name)
			}
			n = int64(x)
		case int:
			n = int64(x)
		case int64:
			n = x
		default:
			return nil, fmt.Errorf("%s: must be an integer", name)
		}
		if p.Minimum != nil && n < *p.Minimum || p.Maximum != nil && n > *p.Maximum {
			return nil, fmt.Errorf("%s: must be from %d to %d", name, *p.Minimum, *p.Maximum)
		}
		return n, nil
	case "boolean":
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s: must be true or false", name)
		}
		return b, nil
	}
	return nil, fmt.Errorf("%s: a type the daemon does not check", name)
}
