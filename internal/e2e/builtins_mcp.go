package e2e

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"image/png"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.starlark.net/starlark"
)

// The MCP sessions a scenario opened, by id. They are the SDK's own client on
// the daemon's /mcp endpoint, over the same connection as the API client, so
// the daemon sees what an AI client's stdio bridge would show it.
type mcpState struct {
	mu   sync.Mutex
	sess map[string]*mcp.ClientSession
	seq  int
}

func (s *Session) mcpState() *mcpState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mcp == nil {
		s.mcp = &mcpState{sess: map[string]*mcp.ClientSession{}}
		s.addCleanupLocked(cleanup{early: true, what: "the MCP sessions the scenario opened", do: func(context.Context) error {
			st := s.mcp
			st.mu.Lock()
			all := st.sess
			st.sess = map[string]*mcp.ClientSession{}
			st.mu.Unlock()
			for _, cs := range all {
				_ = cs.Close()
			}
			return nil
		}})
	}
	return s.mcp
}

func (s *Session) addCleanupLocked(c cleanup) { s.cleanups = append(s.cleanups, c) }

func (s *Session) mcpArg(v starlark.Value) (*mcp.ClientSession, error) {
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("expected an MCP session from mcp_connect, got %s", v.Type())
	}
	idv, _, _ := d.Get(starlark.String("id"))
	id, _ := starlark.AsString(idv)
	st := s.mcpState()
	st.mu.Lock()
	defer st.mu.Unlock()
	cs := st.sess[id]
	if cs == nil {
		return nil, fmt.Errorf("the MCP session %q is closed", id)
	}
	return cs, nil
}

func mcpBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "terminal_sessions", Usage: "terminal_sessions()", API: true,
			Doc: "Lists the terminal sessions that MCP clients hold (GET /terminal-sessions), the way a person sees them: {id, environment, machine, owner, client, state, exit_code, reason, cols, rows, controller, watchers, ...}. Ended sessions stay listed for a few minutes.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("terminal_sessions", args, kwargs); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				list, err := ac.c.TerminalSessions(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(list)
			}},
		{Name: "mcp_screens", Usage: "mcp_screens()", API: true,
			Doc: "Lists the screens that MCP clients hold (GET /mcp/screens), the way a person sees them: {id, environment, machine, kind, owner, client, state, reason, width, height, ...}. Ended screens stay listed for a few minutes, with the reason.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("mcp_screens", args, kwargs); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				list, err := ac.c.MCPScreens(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(list)
			}},
		{Name: "mcp_connect", Usage: `mcp_connect(protocol="")`, API: true,
			Doc: "Connects the Go MCP SDK's client to the daemon's /mcp endpoint on the Unix socket, as an AI client does, and returns {id, tools}: the tools the server offers. protocol asks for an older protocol version such as \"2025-11-25\"; empty is the newest the SDK speaks. Sessions still open when the scenario ends are closed.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var protocol string
				if err := starlark.UnpackArgs("mcp_connect", args, kwargs, "protocol?", &protocol); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
				defer cancel()
				c := mcp.NewClient(&mcp.Implementation{Name: "wei-e2e", Version: "1"}, nil)
				cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{
					Endpoint: strings.TrimSuffix(ac.base, "/wei/1.0") + "/mcp", HTTPClient: ac.hc, DisableStandaloneSSE: true,
				}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
				if err != nil {
					return nil, fmt.Errorf("mcp_connect: %w", err)
				}
				var tools []starlark.Value
				for t, err := range cs.Tools(ctx, nil) {
					if err != nil {
						_ = cs.Close()
						return nil, fmt.Errorf("mcp_connect: listing the tools: %w", err)
					}
					tools = append(tools, starlark.String(t.Name))
				}
				st := s.mcpState()
				st.mu.Lock()
				st.seq++
				id := fmt.Sprintf("mcp%d", st.seq)
				st.sess[id] = cs
				st.mu.Unlock()
				return dictOf("id", id, "tools", starlark.NewList(tools)), nil
			}},
		{Name: "mcp_call", Usage: "mcp_call(mcp, tool, args={}, timeout=60, save_pictures=\"\")", API: true,
			Doc: "Calls an MCP tool and returns {text, is_error, pictures}: the reply's text, whether the server marked it as an error, and the pictures in it as a list of {mime, bytes, width, height, colors (how many distinct colours, up to 1000), rgb_hash (a hash of the colours, the same as screen_picture's of the same pixels)}. save_pictures, a path prefix, also writes each picture to prefix-N.png on the host (for collecting real pictures for tests). A protocol error (no such tool, wrong arguments) fails the scenario.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				var tool string
				var targs starlark.Value = starlark.None
				timeout := number(60)
				var savePictures string
				if err := starlark.UnpackArgs("mcp_call", args, kwargs, "mcp", &sv, "tool", &tool, "args?", &targs, "timeout?", &timeout, "save_pictures?", &savePictures); err != nil {
					return nil, err
				}
				cs, err := s.mcpArg(sv)
				if err != nil {
					return nil, err
				}
				var goArgs map[string]any
				if targs != starlark.None {
					g, err := fromStarlark(targs)
					if err != nil {
						return nil, err
					}
					var ok bool
					if goArgs, ok = g.(map[string]any); !ok {
						return nil, fmt.Errorf("args must be a dict")
					}
				}
				ctx, cancel := context.WithTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
				defer cancel()
				res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: goArgs})
				if err != nil {
					return nil, fmt.Errorf("mcp_call %s: %w", tool, err)
				}
				var b strings.Builder
				pictures := []any{}
				for _, c := range res.Content {
					switch c := c.(type) {
					case *mcp.TextContent:
						b.WriteString(c.Text)
					case *mcp.ImageContent:
						pictures = append(pictures, pictureInfo(c))
						if savePictures != "" {
							if err := os.WriteFile(fmt.Sprintf("%s-%d.png", savePictures, len(pictures)), c.Data, 0o644); err != nil {
								return nil, err
							}
						}
					}
				}
				pl, err := goToStarlark(pictures)
				if err != nil {
					return nil, err
				}
				d := dictOf("text", b.String(), "is_error", res.IsError)
				_ = d.SetKey(starlark.String("pictures"), pl)
				return d, nil
			}},
		{Name: "mcp_close", Usage: "mcp_close(mcp)", API: true,
			Doc: "Ends an MCP session. The terminals it opened stay with the daemon until they are closed or idle.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				if err := starlark.UnpackArgs("mcp_close", args, kwargs, "mcp", &sv); err != nil {
					return nil, err
				}
				cs, err := s.mcpArg(sv)
				if err != nil {
					return nil, err
				}
				d := sv.(*starlark.Dict)
				idv, _, _ := d.Get(starlark.String("id"))
				id, _ := starlark.AsString(idv)
				st := s.mcpState()
				st.mu.Lock()
				delete(st.sess, id)
				st.mu.Unlock()
				_ = cs.Close()
				return starlark.None, nil
			}},
	}
}

// pictureInfo says what a picture in a reply is, for a scenario to check.
func pictureInfo(c *mcp.ImageContent) map[string]any {
	info := map[string]any{"mime": c.MIMEType, "bytes": int64(len(c.Data)), "width": int64(0), "height": int64(0), "colors": int64(0)}
	img, err := png.Decode(bytes.NewReader(c.Data))
	if err != nil {
		info["error"] = err.Error()
		return info
	}
	b := img.Bounds()
	info["width"], info["height"] = int64(b.Dx()), int64(b.Dy())
	seen := map[[3]uint32]struct{}{}
	for y := b.Min.Y; y < b.Max.Y && len(seen) < 1000; y++ {
		for x := b.Min.X; x < b.Max.X && len(seen) < 1000; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			seen[[3]uint32{r, g, bl}] = struct{}{}
		}
	}
	info["colors"] = int64(len(seen))
	hs := fnv.New64a()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			_, _ = hs.Write([]byte{byte(r >> 8), byte(g >> 8), byte(bl >> 8)})
		}
	}
	info["rgb_hash"] = fmt.Sprintf("%016x", hs.Sum64())
	return info
}
