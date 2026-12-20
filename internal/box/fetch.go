package box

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
	"strings"
	"time"
)

// FetchOptions tune Fetch.
type FetchOptions struct {
	// Client is used for the download; nil uses a default with sane timeouts.
	Client *http.Client
	// MaxBytes bounds the download.
	MaxBytes int64
	// Progress is called with the percentage when the size is known (negative
	// when it isn't), at most about once per percent.
	Progress func(percent int)
	// FreeSpace overrides how free disk space is read, for tests.
	FreeSpace FreeSpace
}

// RedactURL returns a URL fit for events, stored parameters, logs and errors:
// without credentials, query string or fragment, which are where secrets
// travel. The host and path stay, so a user can tell what was downloaded.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(invalid URL)"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// redactErr removes the request URL, which net/http repeats in its errors
// along with the query string, leaving the cause.
func redactErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// Fetch downloads an https URL to a new file in dir and returns its path, size
// and SHA-256. A non-empty wantSHA256 must match. The file is removed on any
// failure.
func Fetch(ctx context.Context, rawURL, wantSHA256, dir string, o FetchOptions) (path string, size int64, sum string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", 0, "", fmt.Errorf("%q is not an https URL", RedactURL(rawURL))
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = 32 << 30
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second, ResponseHeaderTimeout: 60 * time.Second,
		}}
	}
	// A redirect to plain http would undo the https requirement.
	cc := *client
	cc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errors.New("refusing a redirect to a URL that is not https")
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, "", fmt.Errorf("download %s: %w", u.Host, redactErr(err))
	}
	resp, err := cc.Do(req)
	if err != nil {
		return "", 0, "", fmt.Errorf("download %s: %w", u.Host, redactErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, "", fmt.Errorf("download %s: %s", u.Host, resp.Status)
	}
	if resp.ContentLength > o.MaxBytes {
		return "", 0, "", fmt.Errorf("the download is %d bytes, over the limit of %d", resp.ContentLength, o.MaxBytes)
	}
	// Before a byte is written: the download, and the conversion after it,
	// need room. Without a length, at least the conversion's fixed part.
	need := SpaceFor(max(resp.ContentLength, 0))
	if err := CheckSpace(o.FreeSpace, dir, need, "the download and its conversion"); err != nil {
		return "", 0, "", err
	}
	f, err := os.CreateTemp(dir, "box-download-*")
	if err != nil {
		return "", 0, "", err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	pw := &progressWriter{total: resp.ContentLength, cb: o.Progress, last: -1}
	n, err := io.Copy(io.MultiWriter(f, h, pw), io.LimitReader(resp.Body, o.MaxBytes+1))
	if err != nil {
		return "", 0, "", fmt.Errorf("download %s: %w", u.Host, err)
	}
	if n > o.MaxBytes {
		return "", 0, "", fmt.Errorf("the download is larger than the limit of %d bytes", o.MaxBytes)
	}
	sum = hex.EncodeToString(h.Sum(nil))
	if want := strings.ToLower(wantSHA256); want != "" && want != sum {
		return "", 0, "", fmt.Errorf("checksum mismatch: the download has SHA-256 %s but %s was expected", sum, want)
	}
	if err := f.Close(); err != nil {
		return "", 0, "", err
	}
	return f.Name(), n, sum, nil
}

type progressWriter struct {
	total int64
	n     int64
	last  int
	cb    func(int)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	if p.cb != nil && p.total > 0 {
		if pct := int(p.n * 100 / p.total); pct != p.last {
			p.last = pct
			p.cb(pct)
		}
	}
	return len(b), nil
}
