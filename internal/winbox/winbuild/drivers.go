package winbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/box"
)

// Driver is a file that the build needs and that is fetched from its maker.
type Driver struct {
	// Name says what it is, for messages.
	Name string
	// File is its name in the cache.
	File string
	// URL is where its maker publishes it (https only).
	URL string
	// SHA256 is the hash of the file, lower case hex. A file with another
	// hash is never used.
	SHA256 string
	// Size is the size in bytes; the download is cut off beyond it.
	Size int64
	// Maker is who it comes from, for the question that asks for agreement.
	Maker string
}

// The pinned versions. Both were tried together in the trial of 2026-12-18.
var (
	// VirtioWin is the virtio-win driver disc, version 0.1.285. Version 0.1.285
	// has a fault in its vsock driver (`incus exec` times out after a few
	// calls): the build asks the guest few things and restarts it once when
	// that happens. A later version is taken only after the build is tried with it.
	VirtioWin = Driver{
		Name: "virtio-win drivers 0.1.285", File: "virtio-win-0.1.285.iso",
		URL:    "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/virtio-win-0.1.285-1/virtio-win-0.1.285.iso",
		SHA256: "e14cf2b94492c3e925f0070ba7fdfedeb2048c91eea9c5a5afb30232a3976331", Size: 789645312, Maker: "the Fedora project (fedorapeople.org)",
	}
	// WinFsp is the file system driver for synced folders, version 2.2.
	WinFsp = Driver{
		Name: "WinFsp 2.2", File: "winfsp-2.2.26323.msi",
		URL:    "https://github.com/winfsp/winfsp/releases/download/v2.2/winfsp-2.2.26323.msi",
		SHA256: "36ce01f9eedbbe6842b7fb4bedc79d7d4f71983e8aceb6877b46a07b331c7e19", Size: 2220032, Maker: "the WinFsp project (github.com)",
	}
)

// DroppedVirtio is the name of a virtio-win disc that the person put in the
// drivers folder themselves; it is used as it is, not checked against a hash.
const DroppedVirtio = "virtio-win.iso"

// Drivers is the cache of the files that are fetched from their makers, and
// the fetching. Dir is under the daemon's state.
type Drivers struct {
	Dir string
	// HTTP is the client for downloads (nil: one with sensible timeouts).
	HTTP *http.Client
	// Virtio and WinFsp are what to fetch; zero values mean the pinned ones.
	Virtio, WinFsp Driver
	// Free reads the free space of a folder (nil: the real file system).
	Free box.FreeSpace

	mu sync.Mutex // one fetch at a time
}

func (d *Drivers) virtio() Driver {
	if d.Virtio.File == "" {
		return VirtioWin
	}
	return d.Virtio
}

func (d *Drivers) winfsp() Driver {
	if d.WinFsp.File == "" {
		return WinFsp
	}
	return d.WinFsp
}

// Have says which of the two files are in the cache (virtio: ours or the dropped
// one). It doesn't read them.
func (d *Drivers) Have() (virtio, winfsp bool) {
	_, vok := d.cachedName(d.virtio())
	if !vok {
		if st, err := os.Stat(filepath.Join(d.Dir, DroppedVirtio)); err == nil && st.Mode().IsRegular() {
			vok = true
		}
	}
	_, wok := d.cachedName(d.winfsp())
	return vok, wok
}

func (d *Drivers) cachedName(x Driver) (string, bool) {
	p := filepath.Join(d.Dir, x.File)
	st, err := os.Stat(p)
	return p, err == nil && st.Mode().IsRegular() && (x.Size == 0 || st.Size() == x.Size)
}

// Missing lists what a build needs and the cache doesn't have.
func (d *Drivers) Missing() []Driver {
	v, w := d.Have()
	var out []Driver
	if !v {
		out = append(out, d.virtio())
	}
	if !w {
		out = append(out, d.winfsp())
	}
	return out
}

// Paths is where the files are, after Ensure.
type Paths struct {
	Virtio, WinFsp string
	// VirtioDropped says the virtio-win disc is the one the person put there.
	VirtioDropped bool
	WinFspSHA256  string
}

// Ensure makes both files available. What isn't in the cache is fetched only
// when allow is true: the person has agreed to it. Files in the cache are
// checked against their pinned hash every time (a dropped virtio-win disc is
// the exception). progress says how far a download is.
func (d *Drivers) Ensure(ctx context.Context, allow bool, progress func(msg string, pct int)) (Paths, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := os.MkdirAll(d.Dir, 0o755); err != nil {
		return Paths{}, err
	}
	if parts, _ := filepath.Glob(filepath.Join(d.Dir, "*.part-*")); len(parts) > 0 {
		for _, p := range parts { // left by a download that a restart cut short
			_ = os.Remove(p)
		}
	}
	var out Paths
	wf := d.winfsp()
	if err := d.ensureOne(ctx, wf, allow, progress); err != nil {
		return Paths{}, err
	}
	out.WinFsp, out.WinFspSHA256 = filepath.Join(d.Dir, wf.File), wf.SHA256
	vw := d.virtio()
	if p, ok := d.cachedName(vw); ok {
		if err := verify(ctx, p, vw); err != nil {
			return Paths{}, err
		}
		out.Virtio = p
		return out, nil
	}
	if p := filepath.Join(d.Dir, DroppedVirtio); fileExists(p) {
		out.Virtio, out.VirtioDropped = p, true
		return out, nil
	}
	if err := d.ensureOne(ctx, vw, allow, progress); err != nil {
		return Paths{}, err
	}
	out.Virtio = filepath.Join(d.Dir, vw.File)
	return out, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func (d *Drivers) ensureOne(ctx context.Context, x Driver, allow bool, progress func(string, int)) error {
	if p, ok := d.cachedName(x); ok {
		return verify(ctx, p, x)
	}
	if !allow {
		return fmt.Errorf("%s isn't on this computer and the download wasn't agreed to", x.Name)
	}
	if err := box.CheckSpace(d.Free, d.Dir, x.Size+(64<<20), x.Name); err != nil {
		return err
	}
	return d.download(ctx, x, progress)
}

// verify hashes a cached file again: it sat on disk since the last build.
func verify(ctx context.Context, p string, x Driver) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx, f}); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != x.SHA256 {
		return fmt.Errorf("%s in the drivers folder doesn't have the expected checksum (%s); remove it and let it be fetched again", x.File, got[:12])
	}
	return nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (d *Drivers) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second, ResponseHeaderTimeout: time.Minute,
	}}
}

// download fetches x to a temporary file, checks size and hash, and moves it
// into place. Nothing is kept of a download that failed.
func (d *Drivers) download(ctx context.Context, x Driver, progress func(string, int)) error {
	u, err := url.Parse(x.URL)
	if err != nil || (u.Scheme != "https") {
		return fmt.Errorf("%s: the download address must be https", x.Name)
	}
	cl := *d.client()
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 8 {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "https" {
			return fmt.Errorf("redirected to a non-https address")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, x.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "wei")
	resp, err := cl.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", x.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: the server said %s", x.Name, resp.Status)
	}
	if x.Size > 0 && resp.ContentLength > x.Size {
		return fmt.Errorf("download %s: the file is larger than expected (%d bytes)", x.Name, resp.ContentLength)
	}
	tmp, err := os.CreateTemp(d.Dir, x.File+".part-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			tmp.Close()
			os.Remove(name)
		}
	}()
	h := sha256.New()
	var got int64
	last := -1
	buf := make([]byte, 1<<20)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			got += int64(n)
			if x.Size > 0 && got > x.Size {
				return fmt.Errorf("download %s: more than the expected %d bytes", x.Name, x.Size)
			}
			h.Write(buf[:n])
			if _, err := tmp.Write(buf[:n]); err != nil {
				return err
			}
			if pct := int(got * 100 / max(x.Size, got)); progress != nil && pct != last && pct%2 == 0 {
				last = pct
				progress(fmt.Sprintf("Downloading %s: %d MiB", x.Name, got>>20), pct)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("download %s: %w", x.Name, rerr)
		}
	}
	if x.Size > 0 && got != x.Size {
		return fmt.Errorf("download %s: got %d bytes, expected %d", x.Name, got, x.Size)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != x.SHA256 {
		return fmt.Errorf("download %s: the checksum is %s, expected %s; the file is not used", x.Name, sum[:12], x.SHA256[:12])
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		return err
	}
	if err := os.Rename(name, filepath.Join(d.Dir, x.File)); err != nil {
		return err
	}
	done = true
	return nil
}
