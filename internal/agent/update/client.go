package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Updater is the agent's side: it asks the gateway whether there is another program for it, and if so brings it.
type Updater struct {
	Key      ed25519.PublicKey
	OS, Arch string
	// Self is the hash of the program that runs; Gateway the address of the default route (the daemon's bridge).
	Self    func() (string, error)
	Gateway func() (string, error)
	Port    int
	// Dir is where a download is put (the install folder: install moves a file from there into place).
	Dir string
	// Install runs the downloaded program's `install`, detached from this process (it replaces this process).
	Install func(path string) error
	Client  *http.Client
	// BaseURL, for tests, replaces http://GATEWAY:PORT.
	BaseURL string
	// Skip, when it says true, makes Run not look at all (it does not even dial) and say so once: an isolated machine's gateway
	// does not answer on this port, so a look would only time out and be logged every ten minutes. Run asks again each time.
	Skip func() bool
}

// Result says what Once did.
type Result struct {
	Current bool   // nothing to do: this program is the manifest's
	Started bool   // a new program was downloaded and its install started
	SHA256  string // the new program's hash
}

func (u *Updater) base() (string, error) {
	if u.BaseURL != "" {
		return u.BaseURL, nil
	}
	gw, err := u.Gateway()
	if err != nil {
		return "", err
	}
	if net.ParseIP(gw) == nil {
		return "", fmt.Errorf("the gateway %q is not an address", gw)
	}
	port := u.Port
	if port == 0 {
		port = DefaultPort
	}
	return "http://" + net.JoinHostPort(gw, strconv.Itoa(port)), nil
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (u *Updater) get(ctx context.Context, url string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, max)
	}
	return b, nil
}

// Once looks once, and starts the install of a new program when there is one that the key vouches for.
func (u *Updater) Once(ctx context.Context) (Result, error) {
	if len(u.Key) != ed25519.PublicKeySize {
		return Result{}, ErrNoKey
	}
	base, err := u.base()
	if err != nil {
		return Result{}, err
	}
	mb, err := u.get(ctx, base+PathManifest, MaxManifestBytes)
	if err != nil {
		return Result{}, err
	}
	sb, err := u.get(ctx, base+PathSig, MaxManifestBytes)
	if err != nil {
		return Result{}, err
	}
	m, err := Verify(u.Key, mb, sb)
	if err != nil {
		return Result{}, err
	}
	if own, err := strconv.ParseInt(Serial, 10, 64); err == nil && m.Serial < own {
		return Result{}, fmt.Errorf("the manifest is from an earlier build (%d) than this agent (%d)", m.Serial, own)
	}
	e, ok := m.Find(u.OS, u.Arch)
	if !ok {
		return Result{}, fmt.Errorf("the manifest has no program for %s/%s", u.OS, u.Arch)
	}
	self, err := u.Self()
	if err != nil {
		return Result{}, err
	}
	if self == e.SHA256 {
		return Result{Current: true}, nil
	}
	data, err := u.get(ctx, base+PathFiles+e.File, e.Size)
	if err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != e.Size || hex.EncodeToString(sum[:]) != e.SHA256 {
		return Result{}, errors.New("the downloaded program is not the one the signed manifest names")
	}
	var r [6]byte
	_, _ = rand.Read(r[:])
	path := filepath.Join(u.Dir, "wei-agent.net-"+hex.EncodeToString(r[:]))
	if u.OS == "windows" {
		path += ".exe"
	}
	if err := os.WriteFile(path, data, 0o755); err != nil {
		return Result{}, err
	}
	if err := u.Install(path); err != nil {
		_ = os.Remove(path)
		return Result{}, err
	}
	return Result{Started: true, SHA256: e.SHA256}, nil
}

// Run looks now and then until ctx ends: soon after the agent starts, then every interval; a failure is quiet (the
// daemon's endpoint is usually not there, as on a network that is not the daemon's) and waited out with a longer pause.
func (u *Updater) Run(ctx context.Context, first, every time.Duration, logf func(string, ...any)) {
	wait := first
	var lastMsg string
	var skipped bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = every
		if u.Skip != nil && u.Skip() {
			if !skipped {
				skipped = true
				logf("update over the network: not looking, this machine is isolated (the host brings a new agent by its own way)")
			}
			continue
		}
		skipped = false
		res, err := u.Once(ctx)
		switch {
		case err != nil:
			if msg := err.Error(); msg != lastMsg && !errors.Is(err, ErrNoKey) {
				lastMsg = msg
				logf("update over the network: %v", err)
			}
		case res.Started:
			logf("update over the network: the install of a new program was started (%.12s)", res.SHA256)
			return
		}
	}
}
