package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/api"
)

// bearerTransport adds the token to every request, as an AI client that was given one does.
type bearerTransport struct {
	token string
	next  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func mcpWebBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "mcp_connect_web", Usage: `mcp_connect_web(name, allow=["terminal", "screen"])`, API: true,
			Doc: "Makes a token of the daemon's MCP endpoint (named `name`, for every environment, the tools of `allow`) and connects the Go MCP SDK's client to /mcp on the web UI's listener with it as a bearer token, as an AI client on another computer does: the way a person's AI clients page names it is the token's name. Returns {id, tools, token_id}; use `id` with mcp_call. The secret is never returned or logged. The token is revoked, and what it opened ended, when the scenario ends; mcp_close ends the connection only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var name string
				var allow *starlark.List
				if err := starlark.UnpackArgs("mcp_connect_web", args, kwargs, "name", &name, "allow?", &allow); err != nil {
					return nil, err
				}
				var tools []api.MCPAllow
				if allow == nil {
					tools = []api.MCPAllow{"terminal", "screen"}
				} else {
					for i := 0; i < allow.Len(); i++ {
						t, ok := starlark.AsString(allow.Index(i))
						if !ok {
							return nil, errors.New("allow is a list of strings")
						}
						tools = append(tools, api.MCPAllow(t))
					}
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				link, err := ac.c.CreateLoginLink(s.ctx)
				if err != nil {
					return nil, fmt.Errorf("the daemon would not make a login link, so the web listener's address is not known (is the web UI on?): %w", apiErr(err))
				}
				u, err := url.Parse(link.URL)
				if err != nil || u.Host == "" {
					return nil, errors.New("the login link the daemon made is not an address")
				}
				endpoint := u.Scheme + "://" + u.Host + "/mcp"
				created, err := ac.c.CreateMCPToken(s.ctx, api.MCPTokenRequest{Name: name, Environments: []string{"*"}, Allow: tools})
				if err != nil {
					return nil, fmt.Errorf("mcp_connect_web: making the token: %w", apiErr(err))
				}
				tokenID := created.ID
				s.addCleanup(cleanup{what: "the MCP token " + name, do: func(ctx context.Context) error {
					return ac.c.RevokeMCPToken(ctx, tokenID)
				}})
				ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
				defer cancel()
				c := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1"}, nil)
				cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
					Endpoint: endpoint, DisableStandaloneSSE: true,
					HTTPClient: &http.Client{Transport: bearerTransport{token: created.Token, next: http.DefaultTransport}},
				}, nil)
				if err != nil {
					return nil, redact(fmt.Errorf("mcp_connect_web: %w", err), created.Token)
				}
				var names []starlark.Value
				for t, err := range cs.Tools(ctx, nil) {
					if err != nil {
						_ = cs.Close()
						return nil, redact(fmt.Errorf("mcp_connect_web: listing the tools: %w", err), created.Token)
					}
					names = append(names, starlark.String(t.Name))
				}
				st := s.mcpState()
				st.mu.Lock()
				st.seq++
				id := fmt.Sprintf("mcp%d", st.seq)
				st.sess[id] = cs
				st.mu.Unlock()
				return dictOf("id", id, "tools", starlark.NewList(names), "token_id", tokenID), nil
			}},
	}
}

// redact keeps a secret out of an error.
func redact(err error, secret string) error {
	if secret == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "[token]"))
}
