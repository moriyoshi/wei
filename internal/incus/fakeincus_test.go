package incus

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lxc/incus/v7/shared/api"
	"github.com/lxc/incus/v7/shared/ws"
)

// fakeIncus is a small HTTP and WebSocket server that speaks enough of the
// Incus REST protocol on a Unix socket to drive the real Conn. It follows
// what Incus does where the client's behaviour depends on it: operation events
// reach only subscribers that asked for that type, operations can be waited
// on over HTTP, and exec hands out one WebSocket per stream.
type fakeIncus struct {
	t    *testing.T
	sock string

	mu   sync.Mutex
	ln   net.Listener
	http *http.Server
	subs []*evSub
	// subscriptions records the type filter of every events request.
	subscriptions []string
	ops           map[string]*fakeOp
	seq           int
	version       int // bumps on every instance change; the ETag
	instance      api.InstanceFull
	files         map[string][]byte
	fileHdr       map[string]http.Header
	dirs          map[string]bool
	exec          func(*execSession) int
	// refuseExec makes the exec request itself fail, as Incus does for a
	// stopped instance or a request it won't take.
	refuseExec struct {
		code int
		msg  string
	}
	progress map[string]string // operation id to metadata
	// opDelay is how long a state change takes.
	opDelay time.Duration
	// What GET /1.0/metrics answers, and the queries it was asked.
	metricsBody   string
	metricsStatus int
	metricsQuery  []string
	// What Incus knows of image servers: its own copy of their list (alias
	// to fingerprint), which can be older than what the server says now, the
	// images it has, the image each instance was made from, and every image
	// source it was asked to download from.
	imageList   map[string]string
	localImages map[string]*api.Image
	instBase    map[string]string
	imageAsks   []imageAsk
	// What was asked of Incus to make an image from an instance, as it got it (its compression_algorithm in particular).
	publishAsks []api.ImagesPost
	// Compressions that the server has no program for: it refuses them as Incus 7.7 does without zstd installed (every ask is kept in publishAsks).
	noCompressor map[string]bool
	// Custom volume backups, as Incus does them (measured on 7.7, a dir pool): the backup a volume exports, the archives imported (by the
	// name they were given) and the exports asked for.
	volBackup    []byte
	volImports   map[string][]byte
	volBackupAsk []api.StorageVolumeBackupsPost
}

// imageAsk is one request to download an image from a server, as Incus got it.
type imageAsk struct {
	Server, Protocol, Alias, Fingerprint, Type string
}

type evSub struct {
	c     *websocket.Conn
	types map[string]bool
	mu    sync.Mutex
}

type fakeOp struct {
	api.Operation
	done     chan struct{}
	finished bool
	// cancelled closes when a client deletes the operation.
	cancelled chan struct{}
	secrets   map[string]chan *websocket.Conn
}

var upgrader = websocket.Upgrader{}

func newFakeIncus(t *testing.T) *fakeIncus {
	t.Helper()
	// Unix socket paths are short; the test's temp directory may not be.
	dir, err := os.MkdirTemp("", "fi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeIncus{
		t: t, sock: filepath.Join(dir, "s.sock"),
		ops: map[string]*fakeOp{}, files: map[string][]byte{}, fileHdr: map[string]http.Header{},
		dirs: map[string]bool{"/": true, "/root": true}, version: 1, opDelay: 150 * time.Millisecond,
		progress:  map[string]string{},
		imageList: map[string]string{}, localImages: map[string]*api.Image{}, instBase: map[string]string{},
	}
	f.instance = api.InstanceFull{Instance: api.Instance{Name: "web", Status: "Stopped", StatusCode: api.Stopped, Config: map[string]string{}}}
	f.start()
	t.Cleanup(f.stop)
	return f
}

func (f *fakeIncus) start() {
	_ = os.Remove(f.sock)
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		f.t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/1.0", f.handleRoot)
	mux.HandleFunc("/1.0/events", f.handleEvents)
	mux.HandleFunc("/1.0/instances/web", f.handleInstance)
	mux.HandleFunc("/1.0/instances/web/state", f.handleState)
	mux.HandleFunc("/1.0/instances/web/exec", f.handleExec)
	mux.HandleFunc("/1.0/instances/web/files", f.handleFiles)
	mux.HandleFunc("/1.0/operations/", f.handleOperations)
	mux.HandleFunc("/1.0/instances", f.handleInstancesPost)
	mux.HandleFunc("/1.0/images", f.handleImages)
	mux.HandleFunc("/1.0/images/", f.handleImage)
	mux.HandleFunc("/1.0/metrics", f.handleMetrics)
	mux.HandleFunc("/1.0/storage-pools/", f.handleVolumeBackups)
	srv := &http.Server{Handler: mux}
	f.mu.Lock()
	f.ln, f.http = ln, srv
	f.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
}

// stop kills the server and every connection, as Incus restarting would.
func (f *fakeIncus) stop() {
	f.mu.Lock()
	srv := f.http
	f.http = nil
	subs := f.subs
	f.subs = nil
	f.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
	for _, s := range subs {
		_ = s.c.Close()
	}
}

// dropEvents closes every event WebSocket but keeps the server up.
func (f *fakeIncus) dropEvents() {
	f.mu.Lock()
	subs := f.subs
	f.subs = nil
	f.mu.Unlock()
	for _, s := range subs {
		_ = s.c.Close()
	}
}

func (f *fakeIncus) waitSubscribers(n int) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		have := len(f.subs)
		f.mu.Unlock()
		if have >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("no %d event subscribers", n)
}

func (f *fakeIncus) subscriptionTypes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.subscriptions...)
}

func send(w http.ResponseWriter, code int, v map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func syncOK(w http.ResponseWriter, md any) {
	b, _ := json.Marshal(md)
	send(w, 200, map[string]any{"type": "sync", "status": "Success", "status_code": 200, "metadata": json.RawMessage(b)})
}

func fail(w http.ResponseWriter, code int, msg string) {
	send(w, code, map[string]any{"type": "error", "error": msg, "error_code": code})
}

func (f *fakeIncus) handleRoot(w http.ResponseWriter, r *http.Request) {
	exts := []string{"instances", "instance_get_full", "events", "operation_wait", "container_exec_user_group_cwd",
		"directory_manipulation", "file_delete", "file_symlinks", "file_append", "network", "storage", "projects", "resources",
		"custom_volume_backup", "direct_backup", "backup_override_name", "storage_volume_backup_import", "image_compression_algorithm"}
	syncOK(w, api.Server{
		ServerUntrusted: api.ServerUntrusted{APIExtensions: exts, APIStatus: "stable", APIVersion: "1.0", Auth: "trusted"},
		Environment:     api.ServerEnvironment{ServerVersion: "7.7.0", Driver: "lxc | qemu"},
	})
}

func (f *fakeIncus) handleEvents(w http.ResponseWriter, r *http.Request) {
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s := &evSub{c: c, types: map[string]bool{}}
	for _, t := range strings.Split(r.FormValue("type"), ",") {
		if t != "" {
			s.types[t] = true
		}
	}
	f.mu.Lock()
	f.subscriptions = append(f.subscriptions, r.FormValue("type"))
	f.subs = append(f.subs, s)
	f.mu.Unlock()
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

// broadcast sends an event to the subscribers that asked for its type.
func (f *fakeIncus) broadcast(typ string, md any) {
	b, _ := json.Marshal(md)
	ev := api.Event{Type: typ, Timestamp: time.Now(), Metadata: b}
	f.mu.Lock()
	subs := append([]*evSub(nil), f.subs...)
	f.mu.Unlock()
	for _, s := range subs {
		if len(s.types) == 0 || s.types[typ] {
			s.mu.Lock()
			_ = s.c.WriteJSON(ev)
			s.mu.Unlock()
		}
	}
}

func (f *fakeIncus) lifecycle(action, source string) {
	f.broadcast(api.EventTypeLifecycle, api.EventLifecycle{Action: action, Source: source})
}

// newOp registers an operation and answers the request that created it.
func (f *fakeIncus) newOp(w http.ResponseWriter, class string, md map[string]any) *fakeOp {
	f.mu.Lock()
	f.seq++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.seq)
	op := &fakeOp{
		Operation: api.Operation{
			ID: id, Class: class, Status: "Running", StatusCode: api.Running, Description: "test",
			CreatedAt: time.Now(), UpdatedAt: time.Now(), Resources: map[string][]string{}, Metadata: md,
		},
		done: make(chan struct{}), cancelled: make(chan struct{}), secrets: map[string]chan *websocket.Conn{},
	}
	f.ops[id] = op
	snapshot := op.Operation
	f.mu.Unlock()
	b, _ := json.Marshal(snapshot)
	send(w, 202, map[string]any{
		"type": "async", "status": "Operation created", "status_code": 100,
		"operation": "/1.0/operations/" + id, "metadata": json.RawMessage(b),
	})
	return op
}

func (f *fakeIncus) finish(op *fakeOp, status api.StatusCode, err string, md map[string]any) {
	f.mu.Lock()
	if op.finished {
		f.mu.Unlock()
		return
	}
	op.finished = true
	op.StatusCode, op.Status, op.Err = status, status.String(), err
	for k, v := range md {
		if op.Metadata == nil {
			op.Metadata = map[string]any{}
		}
		op.Metadata[k] = v
	}
	snapshot := op.Operation
	close(op.done)
	f.mu.Unlock()
	f.broadcast("operation", snapshot)
}

func (f *fakeIncus) snapshotOp(op *fakeOp) api.Operation {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := op.Operation
	if md, ok := f.progress[op.ID]; ok {
		o.Metadata = map[string]any{"download_progress": md}
	}
	return o
}

func (f *fakeIncus) handleOperations(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/1.0/operations/")
	id, sub, _ := strings.Cut(rest, "/")
	f.mu.Lock()
	op := f.ops[id]
	f.mu.Unlock()
	if op == nil {
		fail(w, 404, "Operation not found")
		return
	}
	switch {
	case sub == "websocket":
		f.operationWebsocket(w, r, op)
	case sub == "wait":
		select {
		case <-op.done:
		case <-r.Context().Done():
			return
		case <-time.After(10 * time.Second):
		}
		syncOK(w, f.snapshotOp(op))
	case r.Method == http.MethodDelete:
		f.mu.Lock()
		select {
		case <-op.cancelled:
		default:
			close(op.cancelled)
		}
		f.mu.Unlock()
		f.finish(op, api.Cancelled, "", nil)
		syncOK(w, nil)
	default:
		syncOK(w, f.snapshotOp(op))
	}
}

func (f *fakeIncus) handleInstance(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	etag := fmt.Sprintf("\"v%d\"", f.version)
	f.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("ETag", etag)
		f.mu.Lock()
		inst := f.instance
		f.mu.Unlock()
		syncOK(w, inst)
	case http.MethodPut:
		if m := r.Header.Get("If-Match"); m != "" && m != etag {
			fail(w, 412, "ETag doesn't match")
			return
		}
		var put api.InstancePut
		if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
			fail(w, 400, err.Error())
			return
		}
		op := f.newOp(w, "task", nil)
		go func() {
			time.Sleep(f.opDelay)
			f.mu.Lock()
			f.instance.Config = put.Config
			f.version++
			f.mu.Unlock()
			f.finish(op, api.Success, "", nil)
		}()
	default:
		fail(w, 405, "method")
	}
}

// handleState starts or stops the instance. Completion is announced by an
// operation event only, and by the wait endpoint, like Incus.
func (f *fakeIncus) handleState(w http.ResponseWriter, r *http.Request) {
	var put api.InstanceStatePut
	if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
		fail(w, 400, err.Error())
		return
	}
	op := f.newOp(w, "task", nil)
	go func() {
		time.Sleep(f.opDelay)
		f.mu.Lock()
		if put.Action == "start" {
			f.instance.Status, f.instance.StatusCode = "Running", api.Running
		} else {
			f.instance.Status, f.instance.StatusCode = "Stopped", api.Stopped
		}
		f.version++
		f.mu.Unlock()
		f.lifecycle("instance-"+put.Action+"ed", "/1.0/instances/web")
		f.finish(op, api.Success, "", nil)
	}()
}

// --- files --------------------------------------------------------------------------------

func (f *fakeIncus) handleFiles(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		data, ok := f.files[p]
		if !ok {
			fail(w, 404, "No such file")
			return
		}
		h := f.fileHdr[p]
		for _, k := range []string{"X-Incus-uid", "X-Incus-gid", "X-Incus-mode", "X-Incus-type"} {
			w.Header().Set(k, h.Get(k))
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	case http.MethodPost:
		if !f.dirs[path.Dir(p)] {
			// Incus doesn't read the body of a request it refuses, and the
			// connection goes away with the answer; a client still sending
			// sees a broken pipe before it can read it.
			if hj, ok := w.(http.Hijacker); ok && r.ContentLength > 1<<20 {
				conn, _, err := hj.Hijack()
				if err == nil {
					body := `{"type":"error","error":"Not Found","error_code":404}`
					_, _ = fmt.Fprintf(conn, "HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
					_ = conn.Close()
					return
				}
			}
			fail(w, 404, "No such directory")
			return
		}
		if r.Header.Get("X-Incus-type") == "directory" {
			f.dirs[p] = true
			syncOK(w, nil)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.files[p], f.fileHdr[p] = b, r.Header.Clone()
		syncOK(w, nil)
	default:
		fail(w, 405, "method")
	}
}

// --- exec ---------------------------------------------------------------------------------

// execAgentOffline is a fake command's way to say the guest agent of a VM
// isn't running yet.
const execAgentOffline = -2

// execSession is what a fake command sees.
type execSession struct {
	Post   api.InstanceExecPost
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Control carries what the client sent on the control socket.
	Control <-chan api.InstanceExecControl
	// Cancelled closes when the operation is deleted.
	Cancelled <-chan struct{}
}

func (f *fakeIncus) handleExec(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	refuse := f.refuseExec
	f.mu.Unlock()
	if refuse.code != 0 {
		fail(w, refuse.code, refuse.msg)
		return
	}
	var post api.InstanceExecPost
	if err := json.NewDecoder(r.Body).Decode(&post); err != nil {
		fail(w, 400, err.Error())
		return
	}
	names := []string{"control", "0"}
	if !post.Interactive {
		names = append(names, "1", "2")
	}
	fds := map[string]any{}
	secrets := map[string]chan *websocket.Conn{}
	for i, n := range names {
		sec := fmt.Sprintf("secret-%s-%d", n, i)
		fds[n] = sec
		secrets[sec] = make(chan *websocket.Conn, 1)
	}
	op := f.newOp(w, "websocket", map[string]any{"fds": fds})
	f.mu.Lock()
	op.secrets = secrets
	handler := f.exec
	f.mu.Unlock()

	go func() {
		conns := map[string]*websocket.Conn{}
		for i, n := range names {
			select {
			case c := <-secrets[fmt.Sprintf("secret-%s-%d", n, i)]:
				conns[n] = c
			case <-time.After(5 * time.Second):
				f.finish(op, api.Failure, "websockets never connected", nil)
				return
			}
		}
		ctl := make(chan api.InstanceExecControl, 32)
		go func() {
			defer close(ctl)
			for {
				var m api.InstanceExecControl
				if err := conns["control"].ReadJSON(&m); err != nil {
					return
				}
				ctl <- m
			}
		}()
		sess := &execSession{
			Post: post, Stdin: ws.NewWrapper(conns["0"]), Control: ctl, Cancelled: op.cancelled,
		}
		var out1, out2 io.WriteCloser
		if post.Interactive {
			out1 = ws.NewWrapper(conns["0"])
			sess.Stdout, sess.Stderr = out1, io.Discard
		} else {
			out1, out2 = ws.NewWrapper(conns["1"]), ws.NewWrapper(conns["2"])
			sess.Stdout, sess.Stderr = out1, out2
		}
		code := 0
		if handler != nil {
			code = handler(sess)
		}
		_ = out1.Close()
		if out2 != nil {
			_ = out2.Close()
		}
		// Incus reports a missing or unexecutable command as a failed
		// operation (its message, and the status still in the metadata), not
		// as a finished one with a status to read.
		switch code {
		case 127:
			f.finish(op, api.Failure, "Command not found", map[string]any{"return": float64(code)})
		case 126:
			f.finish(op, api.Failure, "Command not executable", map[string]any{"return": float64(code)})
		case execAgentOffline:
			f.finish(op, api.Failure, "VM agent isn't currently running", map[string]any{"return": float64(-1)})
		default:
			f.finish(op, api.Success, "", map[string]any{"return": float64(code)})
		}
		time.Sleep(200 * time.Millisecond)
		for _, c := range conns {
			_ = c.Close()
		}
	}()
}

func (f *fakeIncus) operationWebsocket(w http.ResponseWriter, r *http.Request, op *fakeOp) {
	f.mu.Lock()
	ch := op.secrets[r.FormValue("secret")]
	f.mu.Unlock()
	if ch == nil {
		fail(w, 403, "bad secret")
		return
	}
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ch <- c
}

func (f *fakeIncus) handleMetrics(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.metricsQuery = append(f.metricsQuery, r.URL.RawQuery)
	body, status := f.metricsBody, f.metricsStatus
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// incusImageList sets what Incus has in its copy of an image server's list: the
// image that alias names. Incus reads the list again an hour after it last did,
// so a release published since is missing from it.
func (f *fakeIncus) incusImageList(alias, fp string) {
	f.mu.Lock()
	f.imageList[alias] = fp
	f.mu.Unlock()
}

// asks returns the download requests Incus has had.
func (f *fakeIncus) asks() []imageAsk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]imageAsk(nil), f.imageAsks...)
}

// lookupLocked is how Incus finds an image on a server: by the name it was
// given, then by fingerprint, in its own copy of the list. It fails as Incus does
// for what that list lacks.
func (f *fakeIncus) lookupLocked(alias, fp string) (string, error) {
	ref := alias
	if ref == "" {
		ref = fp
	}
	if v, ok := f.imageList[ref]; ok {
		return v, nil
	}
	for _, v := range f.imageList {
		if v == ref {
			return v, nil
		}
	}
	return "", fmt.Errorf("Failed getting remote image info: Failed getting image: The requested image couldn't be found")
}

// later finishes op once the download is done, or has failed.
func (f *fakeIncus) later(op *fakeOp, err error, md map[string]any) {
	go func() {
		time.Sleep(20 * time.Millisecond)
		if err != nil {
			f.finish(op, api.Failure, err.Error(), nil)
			return
		}
		f.finish(op, api.Success, "", md)
	}()
}

// handleInstancesPost creates an instance from an image on an image server.
func (f *fakeIncus) handleInstancesPost(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req api.InstancesPost
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, 400, err.Error())
		return
	}
	src := req.Source
	f.mu.Lock()
	f.imageAsks = append(f.imageAsks, imageAsk{src.Server, src.Protocol, src.Alias, src.Fingerprint, string(req.Type)})
	fp, err := f.lookupLocked(src.Alias, src.Fingerprint)
	if err == nil {
		f.instBase[req.Name] = fp
		if f.localImages[fp] == nil {
			f.localImages[fp] = &api.Image{Fingerprint: fp, Type: "container"}
		}
	}
	f.mu.Unlock()
	op := f.newOp(w, "task", nil)
	f.later(op, err, nil)
}

// handleImages lists the images (GET) and downloads one (POST).
func (f *fakeIncus) handleImages(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		var urls []string
		for fp := range f.localImages {
			urls = append(urls, "/1.0/images/"+fp)
		}
		f.mu.Unlock()
		syncOK(w, urls)
	case http.MethodPost:
		var post api.ImagesPost
		if err := json.NewDecoder(r.Body).Decode(&post); err != nil || post.Source == nil {
			fail(w, 400, "bad image request")
			return
		}
		src := post.Source
		if src.Type == "instance" {
			// An image made from an instance: the fingerprint is made up from its name.
			fp := fmt.Sprintf("%064x", len(post.Properties)+len(src.Name))
			f.mu.Lock()
			f.publishAsks = append(f.publishAsks, post)
			if f.noCompressor[post.CompressionAlgorithm] {
				f.mu.Unlock()
				fail(w, 400, fmt.Sprintf("Compression algorithm %q isn't supported on this system", post.CompressionAlgorithm))
				return
			}
			f.localImages[fp] = &api.Image{Fingerprint: fp, Type: "container", ImagePut: api.ImagePut{Properties: post.Properties}}
			f.mu.Unlock()
			f.later(f.newOp(w, "task", nil), nil, map[string]any{"fingerprint": fp})
			return
		}
		f.mu.Lock()
		f.imageAsks = append(f.imageAsks, imageAsk{src.Server, src.Protocol, src.Alias, src.Fingerprint, src.ImageType})
		fp, err := f.lookupLocked(src.Alias, src.Fingerprint)
		if err == nil && f.localImages[fp] == nil {
			f.localImages[fp] = &api.Image{Fingerprint: fp, Type: "container", ImagePut: api.ImagePut{Properties: map[string]string{"os": "Debian"}}}
		}
		f.mu.Unlock()
		op := f.newOp(w, "task", nil)
		f.later(op, err, map[string]any{"fingerprint": fp})
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleImage reads (GET) and changes (PUT) one local image.
func (f *fakeIncus) handleImage(w http.ResponseWriter, r *http.Request) {
	fp := strings.TrimPrefix(r.URL.Path, "/1.0/images/")
	if fp == "aliases" && r.Method == http.MethodPost {
		syncOK(w, nil)
		return
	}
	f.mu.Lock()
	img := f.localImages[fp]
	f.mu.Unlock()
	if img == nil {
		fail(w, 404, "Image not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		c := *img
		f.mu.Unlock()
		w.Header().Set("ETag", `"i1"`)
		syncOK(w, c)
	case http.MethodPut:
		var put api.ImagePut
		if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
			fail(w, 400, err.Error())
			return
		}
		f.mu.Lock()
		img.Properties = put.Properties
		f.mu.Unlock()
		syncOK(w, nil)
	default:
		fail(w, 405, "method not allowed")
	}
}

// handleVolumeBackups answers what a backup of a custom volume asks of Incus: a direct export (a POST to .../backups that accepts
// application/octet-stream) is the archive itself, and Incus refuses it when the request names a backup ("No backup name can be set when
// requesting a direct backup with Accept: application/octet-stream"); an import (a POST of the archive to .../volumes/custom) is an operation
// and takes the name in X-Incus-name.
func (f *fakeIncus) handleVolumeBackups(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // 1.0 storage-pools P volumes custom [V backups]
	switch {
	case r.Method == http.MethodPost && len(parts) == 7 && parts[3] == "volumes" && parts[4] == "custom" && parts[6] == "backups":
		var req api.StorageVolumeBackupsPost
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, 400, err.Error())
			return
		}
		f.mu.Lock()
		f.volBackupAsk = append(f.volBackupAsk, req)
		body := f.volBackup
		f.mu.Unlock()
		if r.Header.Get("Accept") != "application/octet-stream" {
			fail(w, 400, "this fake does only direct backups")
			return
		}
		if req.Name != "" {
			fail(w, 400, "No backup name can be set when requesting a direct backup with Accept: application/octet-stream")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(body)
	case r.Method == http.MethodPost && len(parts) == 5 && parts[3] == "volumes" && parts[4] == "custom":
		data, _ := io.ReadAll(r.Body)
		name := r.Header.Get("X-Incus-name")
		f.mu.Lock()
		if f.volImports == nil {
			f.volImports = map[string][]byte{}
		}
		_, dup := f.volImports[name]
		if !dup {
			f.volImports[name] = data
		}
		f.mu.Unlock()
		op := f.newOp(w, "task", nil)
		if dup {
			f.finish(op, api.Failure, "Volume by that name already exists", nil)
			return
		}
		f.finish(op, api.Success, "", nil)
	default:
		fail(w, 404, "not found")
	}
}
