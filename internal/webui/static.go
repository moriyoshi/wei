package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FS is the file system the UI is served from.
type FS = fs.FS

const missingUI = `The web UI is not built into this daemon.

Run "make ui" and rebuild the daemon (make build). The provisioning API
still works on the Unix socket.
`

// Go's mime table depends on the system's files, which minimal images lack;
// with nosniff on, a wrong type would stop scripts and styles from running.
var contentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
	".woff":  "font/woff",
	".wasm":  "application/wasm",
	".txt":   "text/plain; charset=utf-8",
	".map":   "application/json",
}

func contentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := contentTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	files := s.opts.Files
	if st, err := fs.Stat(files, "index.html"); err != nil || st.IsDir() {
		http.Error(w, missingUI, http.StatusServiceUnavailable)
		return
	}

	p := path.Clean("/" + r.URL.Path)
	name := strings.TrimPrefix(p, "/")
	if name == "" {
		name = "index.html"
	}
	isAsset := p == "/assets" || strings.HasPrefix(p, "/assets/")

	if !hidden(name) {
		if data, ok := readFile(files, name); ok {
			s.send(w, r, name, data, isAsset)
			return
		}
	}
	if isAsset {
		http.NotFound(w, r)
		return
	}
	// A client-side route (/environments/shop): the app decides what to show.
	data, _ := readFile(files, "index.html")
	s.send(w, r, "index.html", data, false)
}

// hidden reports whether any path element is a dot-file, such as the
// .gitkeep that keeps the dist directory in version control.
func hidden(name string) bool {
	for _, el := range strings.Split(name, "/") {
		if strings.HasPrefix(el, ".") {
			return true
		}
	}
	return false
}

func readFile(files fs.FS, name string) ([]byte, bool) {
	if !fs.ValidPath(name) {
		return nil, false
	}
	st, err := fs.Stat(files, name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	data, err := fs.ReadFile(files, name)
	return data, err == nil
}

// gzipCache keeps the compressed form of the files that are worth sending
// compressed. The embedded UI never changes while the daemon runs, so each
// file is compressed once; the cache is bounded in files and in bytes in case
// a UI directory is served from disk and replaced.
type gzipCache struct {
	mu    sync.Mutex
	files map[string]gzipped
	bytes int
}

type gzipped struct {
	etag string // of the uncompressed content
	data []byte
}

const (
	gzipMinSize  = 64 << 10
	gzipMaxFiles = 16
	gzipMaxBytes = 32 << 20
)

// compressible says which files are sent compressed: WebAssembly, which
// compresses to about a quarter and is megabytes, the one asset where it
// matters. Scripts and styles are small enough to go as they are.
func compressible(name string, size int) bool {
	return strings.EqualFold(path.Ext(name), ".wasm") && size >= gzipMinSize
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		tok, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(tok), "gzip") {
			continue
		}
		params = strings.ReplaceAll(strings.ToLower(params), " ", "")
		if q, ok := strings.CutPrefix(params, "q="); ok {
			f, err := strconv.ParseFloat(q, 64)
			return err == nil && f > 0
		}
		return true
	}
	return false
}

// etagOf names a file's content. It is the whole content's hash, so a replaced
// file is never taken for the old one.
func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

func (c *gzipCache) get(name string, data []byte) gzipped {
	etag := etagOf(data)
	c.mu.Lock()
	if g, ok := c.files[name]; ok && g.etag == etag {
		c.mu.Unlock()
		return g
	}
	c.mu.Unlock()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(data)
	_ = zw.Close()
	g := gzipped{etag: etag, data: buf.Bytes()}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files == nil || len(c.files) >= gzipMaxFiles || c.bytes+len(g.data) > gzipMaxBytes {
		c.files, c.bytes = map[string]gzipped{}, 0
	}
	c.files[name] = g
	c.bytes += len(g.data)
	return g
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, name string, data []byte, asset bool) {
	h := w.Header()
	h.Set("Content-Type", contentType(name))
	if compressible(name, len(data)) {
		// The type stays application/wasm: the encoding is only how it
		// travels. An ETag lets a browser revalidate a file that is not under
		// the hashed assets/ path without fetching it again.
		h.Add("Vary", "Accept-Encoding")
		if acceptsGzip(r) {
			g := s.gz.get(name, data)
			h.Set("Content-Encoding", "gzip")
			h.Set("ETag", strings.TrimSuffix(g.etag, `"`)+`-gzip"`)
			data = g.data
		} else {
			h.Set("ETag", etagOf(data))
		}
	}
	if asset {
		// The build puts a content hash in every asset's name, so a given
		// URL never changes.
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
