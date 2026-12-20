package provision

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/coder/websocket"
)

func readAll(r io.Reader) ([]byte, error) { return io.ReadAll(r) }

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// wsOptions returns the options for accepting a WebSocket. The library
// checks the Origin against the Host itself, which is enough for the loopback
// listener. For a public URL it is not: the Host a proxy sends may carry a
// default port that a browser leaves out of the Origin, and the page's scheme
// is https. The web listener has already compared Host and Origin with the
// public URL and recorded it (WithOrigin), so the Origin is allowed to be
// exactly that one, scheme included, and nothing else.
func wsOptions(r *http.Request, base *websocket.AcceptOptions) *websocket.AcceptOptions {
	o := OriginFrom(r.Context())
	if !strings.Contains(o, "://") {
		return base
	}
	var opts websocket.AcceptOptions
	if base != nil {
		opts = *base
	}
	// path.Match's special characters can't be in a validated origin except
	// the brackets of an IPv6 literal.
	esc := strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`, "*", `\*`, "?", `\?`).Replace(o)
	opts.OriginPatterns = []string{esc}
	return &opts
}
