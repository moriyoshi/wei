package client_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/isoinspect/isoinspecttest"
)

// lossy loses the answer to the nth PATCH (the piece arrives; the client
// sees an error).
type lossy struct {
	rt      http.RoundTripper
	patches atomic.Int32
	lose    int32
}

func (l *lossy) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.rt.RoundTrip(r)
	if err == nil && r.Method == "PATCH" && l.patches.Add(1) == l.lose {
		resp.Body.Close()
		return nil, errors.New("connection reset by peer (simulated)")
	}
	return resp, err
}

func (r *rig) lossyClient(lose int32) (*client.Client, *lossy) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", r.socket)
	}}
	l := &lossy{rt: tr, lose: lose}
	return client.NewUnix(r.socket, client.WithHTTPClient(&http.Client{Transport: l})), l
}

func TestUploadInPiecesAndResume(t *testing.T) {
	r := startDaemon(t)
	ctx := ctxT(t)
	data := make([]byte, 2*api.UploadPieceMax+12345)
	rand.New(rand.NewSource(1)).Read(data)
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])

	// A lost answer: the piece is there, the client goes on.
	c, l := r.lossyClient(2)
	var last int64
	res, err := c.UploadInPieces(ctx, bytes.NewReader(data), int64(len(data)), "a.iso", "", nil, func(sent, total int64) { last = sent })
	if err != nil {
		t.Fatal(err)
	}
	if string(res.ID) != want || res.Size != int64(len(data)) || last != int64(len(data)) {
		t.Fatalf("%+v last=%d", res, last)
	}
	if l.patches.Load() < 3 {
		t.Fatalf("%d pieces", l.patches.Load())
	}

	// Resume: the first piece went, then the program ended; a second try with
	// the session's ID sends only the rest.
	s, err := r.c.CreateUploadSession(ctx, int64(len(data)), "b.iso")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.c.SendUploadPiece(ctx, s.ID, 0, data[:api.UploadPieceMax]); err != nil {
		t.Fatal(err)
	}
	c2, l2 := r.lossyClient(0)
	var first int64 = -1
	res, err = c2.UploadInPieces(ctx, bytes.NewReader(data), int64(len(data)), "b.iso", s.ID, nil, func(sent, total int64) {
		if first < 0 {
			first = sent
		}
	})
	if err != nil || string(res.ID) != want {
		t.Fatalf("%v %+v", err, res)
	}
	if first != api.UploadPieceMax || l2.patches.Load() != 2 {
		t.Fatalf("resumed from %d with %d pieces", first, l2.patches.Load())
	}

	// A session that is gone starts again.
	res, err = r.c.UploadInPieces(ctx, bytes.NewReader(data[:100]), 100, "c", strings.Repeat("0", 32), nil, nil)
	if err != nil || res.Size != 100 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestWindowsBoxThroughTheClient(t *testing.T) {
	r := startDaemon(t)
	ctx := ctxT(t)
	iso := append([]byte(isoinspecttest.Magic), 0, 0, 0)
	up, err := r.c.UploadInPieces(ctx, bytes.NewReader(iso), int64(len(iso)), "w.iso", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	disc, err := r.c.InspectWindowsUpload(ctx, string(up.ID))
	if err != nil || len(disc.Editions) != 2 {
		t.Fatalf("%v %+v", err, disc)
	}
	bad, _ := r.c.UploadInPieces(ctx, strings.NewReader("hello"), 5, "x", "", nil, nil)
	if _, err := r.c.InspectWindowsUpload(ctx, string(bad.ID)); !client.IsISORefused(err) {
		t.Fatalf("%v", err)
	}
	sha := isoinspect.TextSHA256(disc.Licences[0].Text)
	if _, err := r.c.CreateWindowsBox(ctx, api.WindowsBoxCreate{Upload: up.ID, Edition: "1", Name: "w", AcceptLicence: true, LicenceSHA256: strings.Repeat("0", 64)}); !client.IsInvalid(err) {
		t.Fatalf("wrong hash: %v", err)
	}
	op, err := r.c.CreateWindowsBox(ctx, api.WindowsBoxCreate{Upload: up.ID, Edition: "1", Name: "w", AcceptLicence: true, LicenceSHA256: sha})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	boxes, _ := r.c.ListBoxes(ctx)
	if len(boxes) != 1 || boxes[0].EvaluationUntil == nil {
		t.Fatalf("%+v", boxes)
	}
}
