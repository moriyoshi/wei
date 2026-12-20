package incus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lxc/incus/v7/shared/api"
)

// An image server that publishes releases, as images.linuxcontainers.org does:
// a simplestreams index that names the newest image under an alias.
type imageServer struct {
	*httptest.Server
	mu    sync.Mutex
	alias map[string]string // alias to fingerprint
}

func newImageServer(t *testing.T) *imageServer {
	t.Helper()
	s := &imageServer{alias: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/streams/v1/index.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"format": "index:1.0", "index": map[string]any{
			"images": map[string]any{"datatype": "image-downloads", "path": "streams/v1/images.json", "format": "products:1.0", "products": []string{"all"}},
		}})
	})
	mux.HandleFunc("/streams/v1/images.json", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		products := map[string]any{}
		n := 0
		for a, fp := range s.alias {
			n++
			products["os:"+a+":"+runtime.GOARCH] = map[string]any{
				"aliases": a, "arch": runtime.GOARCH, "os": "Debian", "release": a, "release_title": a, "version": "13",
				"versions": map[string]any{"20260101_0" + string(rune('0'+n)): map[string]any{"items": map[string]any{
					"incus.tar.gz": map[string]any{"ftype": "incus_combined.tar.gz", "path": "images/" + fp, "sha256": fp, "size": 1000},
				}}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"format": "products:1.0", "content_id": "images", "datatype": "image-downloads", "products": products})
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// publish makes alias name the image fp, as a new build does.
func (s *imageServer) publish(alias, fp string) {
	s.mu.Lock()
	s.alias[alias] = fp
	s.mu.Unlock()
}

func (s *imageServer) ref() ImageRef {
	return ImageRef{Server: s.URL, Protocol: "simplestreams", Alias: "debian", Type: "container"}
}

var (
	oldImage = strings.Repeat("a", 64)
	newImage = strings.Repeat("b", 64)
)

// The image server publishes a new image and we read its list just now; Incus,
// which reads it only once an hour, still has the old one. Naming the new one
// by fingerprint fails there ("The requested image couldn't be found"), so
// the image is asked for by name, and Incus takes the one it knows.
func TestCreateInstanceTakesWhatIncusKnowsWhenItsListIsOlder(t *testing.T) {
	f := newFakeIncus(t)
	srv := newImageServer(t)
	srv.publish("debian", newImage)
	f.incusImageList("debian", oldImage)
	c := NewConn(f.sock)

	var labels []string
	err := c.CreateInstance(context.Background(), api.InstancesPost{Name: "x", Type: api.InstanceTypeContainer}, srv.ref(),
		func(m string, p int) { labels = append(labels, m) })
	if err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	asks := f.asks()
	if len(asks) != 2 {
		t.Fatalf("Incus was asked %d times, want 2 (by fingerprint, then by name): %+v", len(asks), asks)
	}
	if asks[0].Fingerprint != newImage || asks[0].Alias != "" {
		t.Errorf("first ask = %+v, want the fingerprint %s", asks[0], newImage)
	}
	if asks[1].Alias != "debian" || asks[1].Fingerprint != "" || asks[1].Protocol != "simplestreams" || asks[1].Server != srv.URL || asks[1].Type != "container" {
		t.Errorf("second ask = %+v, want the alias debian on %s for a container", asks[1], srv.URL)
	}
	f.mu.Lock()
	base := f.instBase["x"]
	f.mu.Unlock()
	if base != oldImage {
		t.Errorf("instance made from %q, want the image Incus knows, %s", base, oldImage)
	}
	if len(labels) == 0 || !strings.Contains(labels[0], "older") {
		t.Errorf("progress says %q; want a note that Incus's list is older", labels)
	}
}

// The usual case: Incus knows the image, so it is asked once, by fingerprint.
func TestCreateInstanceAsksOnceWhenIncusKnowsTheImage(t *testing.T) {
	f := newFakeIncus(t)
	srv := newImageServer(t)
	srv.publish("debian", newImage)
	f.incusImageList("debian", newImage)
	if err := NewConn(f.sock).CreateInstance(context.Background(), api.InstancesPost{Name: "x", Type: api.InstanceTypeContainer}, srv.ref(), nil); err != nil {
		t.Fatal(err)
	}
	if asks := f.asks(); len(asks) != 1 || asks[0].Fingerprint != newImage {
		t.Fatalf("asks = %+v, want one, by the fingerprint", asks)
	}
}

// A release that is new to Incus altogether can't be had under its name either.
// The error says why, and that waiting helps.
func TestCreateInstanceSaysIncusListIsOldWhenTheNameIsUnknownToo(t *testing.T) {
	f := newFakeIncus(t)
	srv := newImageServer(t)
	srv.publish("debian", newImage)
	f.incusImageList("ubuntu", oldImage)
	err := NewConn(f.sock).CreateInstance(context.Background(), api.InstancesPost{Name: "x", Type: api.InstanceTypeContainer}, srv.ref(), nil)
	if err == nil {
		t.Fatal("CreateInstance succeeded for an image Incus doesn't know")
	}
	for _, want := range []string{"up to an hour", "try again later", `"debian"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if n := len(f.asks()); n != 2 {
		t.Errorf("Incus was asked %d times, want 2: only one second try", n)
	}
}

// Only that answer is tried again: any other failure is returned as it is.
func TestIncusLacksImageIsOnlyTheMissingImage(t *testing.T) {
	for msg, want := range map[string]bool{
		"Failed instance creation: Failed getting remote image info: Failed getting image: The requested image couldn't be found":                                  true,
		"Failed instance creation: The requested image couldn't be found for instance type \"container\", but one was found for instance type \"virtual-machine\"": false,
		"Failed instance creation: Failed loading profile \"x\": Profile not found":                                                                                false,
		"context deadline exceeded": false,
	} {
		if got := incusLacksImage(errors.New(msg)); got != want {
			t.Errorf("incusLacksImage(%q) = %v, want %v", msg, got, want)
		}
	}
}

// box add: the fingerprint of what Incus really downloaded is the one reported,
// and the image's properties are the box's.
func TestCopyImageTakesWhatIncusKnowsWhenItsListIsOlder(t *testing.T) {
	f := newFakeIncus(t)
	srv := newImageServer(t)
	srv.publish("debian", newImage)
	f.incusImageList("debian", oldImage)
	c := NewConn(f.sock)

	fp, err := c.CopyImage(context.Background(), srv.ref(), "box/debian", map[string]string{"box.name": "debian"}, nil)
	if err != nil {
		t.Fatalf("CopyImage: %v", err)
	}
	if fp != oldImage {
		t.Errorf("fingerprint = %s, want what Incus downloaded, %s", fp, oldImage)
	}
	asks := f.asks()
	if len(asks) != 2 || asks[0].Fingerprint != newImage || asks[1].Alias != "debian" || asks[1].Fingerprint != "" || asks[1].Type != "container" {
		t.Errorf("asks = %+v, want the fingerprint first, then the name", asks)
	}
	f.mu.Lock()
	img := f.localImages[oldImage]
	f.mu.Unlock()
	if img == nil || img.Properties["box.name"] != "debian" {
		t.Errorf("image = %+v, want it with the box's properties", img)
	}
}

// An image that was there before keeps its properties (the user's own, or an
// earlier box's), also when it was found by name.
func TestCopyImageByNameKeepsPropertiesOfAnImageAlreadyThere(t *testing.T) {
	f := newFakeIncus(t)
	srv := newImageServer(t)
	srv.publish("debian", newImage)
	f.incusImageList("debian", oldImage)
	f.mu.Lock()
	f.localImages[oldImage] = &api.Image{Fingerprint: oldImage, Type: "container", ImagePut: api.ImagePut{Properties: map[string]string{"mine": "yes"}}}
	f.mu.Unlock()

	fp, err := NewConn(f.sock).CopyImage(context.Background(), srv.ref(), "box/debian", map[string]string{"box.name": "debian"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fp != oldImage {
		t.Errorf("fingerprint = %s, want %s", fp, oldImage)
	}
	f.mu.Lock()
	props := f.localImages[oldImage].Properties
	f.mu.Unlock()
	if props["mine"] != "yes" || props["box.name"] != "" {
		t.Errorf("properties = %v: an existing image must be left alone", props)
	}
}

func TestCopyImageSaysIncusListIsOldWhenTheNameIsUnknownToo(t *testing.T) {
	f := newFakeIncus(t)
	srv := newImageServer(t)
	srv.publish("debian", newImage)
	_, err := NewConn(f.sock).CopyImage(context.Background(), srv.ref(), "box/debian", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "try again later") || !strings.Contains(err.Error(), "up to an hour") {
		t.Fatalf("error = %v, want the list's age and that trying later helps", err)
	}
}

// PublishInstance leaves the compression to the server's setting unless it is asked for none: the request carries the algorithm.
func TestPublishInstanceAsksForTheCompressionItWasGiven(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()
	if _, err := c.PublishInstance(ctx, "web", "box-a", map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PublishInstance(ctx, "web", "box-b", map[string]string{"k": "v"}, PublishWithoutCompression()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.publishAsks) != 2 {
		t.Fatalf("Incus was asked %d times to publish, want 2", len(f.publishAsks))
	}
	if got := f.publishAsks[0].CompressionAlgorithm; got != "" {
		t.Errorf("by default the request names compression %q, want the server's own (empty)", got)
	}
	if got := f.publishAsks[1].CompressionAlgorithm; got != "none" {
		t.Errorf("PublishWithoutCompression: the request names compression %q, want none", got)
	}
}

// PublishWithZstd asks for zstd; a server that has no zstd program (Incus 7.7 says so: `Compression algorithm "zstd" isn't supported on this
// system`) is asked again for none, and a refusal of anything else, or with no fallback, is the caller's error.
func TestPublishInstanceFallsBackWhenTheServerCannotCompress(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	ctx := context.Background()
	algos := func() (out []string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, a := range f.publishAsks {
			out = append(out, a.CompressionAlgorithm)
		}
		f.publishAsks = nil
		return out
	}
	if _, err := c.PublishInstance(ctx, "web", "box-a", nil, PublishWithZstd()); err != nil {
		t.Fatal(err)
	}
	if got := algos(); !slices.Equal(got, []string{"zstd"}) {
		t.Errorf("a server that has zstd was asked for %v, want zstd once", got)
	}
	f.mu.Lock()
	f.noCompressor = map[string]bool{"zstd": true}
	f.mu.Unlock()
	if _, err := c.PublishInstance(ctx, "web", "box-b", nil, PublishWithZstd()); err != nil {
		t.Fatalf("a server without zstd: %v, want the image made uncompressed", err)
	}
	if got := algos(); !slices.Equal(got, []string{"zstd", "none"}) {
		t.Errorf("a server without zstd was asked for %v, want zstd and then none", got)
	}
	// Without a fallback the server's refusal is the answer, in its words.
	_, err := c.PublishInstance(ctx, "web", "box-c", nil, func(o *PublishOptions) { o.Compression = "zstd" })
	if err == nil || !strings.Contains(err.Error(), `Compression algorithm "zstd" isn't supported`) {
		t.Errorf("no fallback asked: error = %v, want the server's refusal", err)
	}
	if got := algos(); !slices.Equal(got, []string{"zstd"}) {
		t.Errorf("no fallback asked: Incus was asked for %v, want zstd once", got)
	}
}
