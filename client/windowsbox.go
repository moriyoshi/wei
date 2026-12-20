package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Uploads in pieces and Windows boxes (api/windowsbox.go).

// CreateUploadSession starts an upload in pieces of a file of size bytes.
func (c *Client) CreateUploadSession(ctx context.Context, size int64, name string) (api.UploadSession, error) {
	var out api.UploadSession
	err := c.do(ctx, "POST", "/uploads/sessions", api.UploadSessionCreate{Size: size, Name: name}, &out)
	return out, err
}

func sessionPath(id string) string { return "/uploads/sessions/" + url.PathEscape(id) }

// GetUploadSession says how far an upload in pieces got.
func (c *Client) GetUploadSession(ctx context.Context, id string) (api.UploadSession, error) {
	var out api.UploadSession
	err := c.do(ctx, "GET", sessionPath(id), nil, &out)
	return out, err
}

// SendUploadPiece sends one piece (at most api.UploadPieceMax bytes) that
// starts at offset.
func (c *Client) SendUploadPiece(ctx context.Context, id string, offset int64, piece []byte) (api.UploadSession, error) {
	req, err := c.newRequest(ctx, "PATCH", sessionPath(id)+"?offset="+strconv.FormatInt(offset, 10), bytes.NewReader(piece), "application/octet-stream")
	if err != nil {
		return api.UploadSession{}, err
	}
	var out api.UploadSession
	err = c.send(req, &out)
	return out, err
}

// DeleteUploadSession gives an upload in pieces up.
func (c *Client) DeleteUploadSession(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", sessionPath(id), nil, nil)
}

// FinishUploadSession stores the file of a session whose bytes are all there.
func (c *Client) FinishUploadSession(ctx context.Context, id string) (api.UploadResult, error) {
	var out api.UploadResult
	err := c.do(ctx, "POST", sessionPath(id)+"/:finish", nil, &out)
	return out, err
}

// IsUploadOffset reports whether err is the 409 for a piece at the wrong
// offset, and where the upload is.
func IsUploadOffset(err error) (received int64, ok bool) {
	var e *Error
	if errors.As(err, &e) && e.StatusCode == http.StatusConflict && e.Code == api.CodeUploadOffset && e.Received != nil {
		return *e.Received, true
	}
	return 0, false
}

// UploadInPieces sends size bytes from r through an upload session and
// finishes it. With resume set to a session's ID (kept from an earlier try)
// it asks the server how far that got and goes on from there; a session that
// is gone starts a new one. progress, if not nil, is called after every piece
// with the bytes the server has. A piece that fails to arrive is sent again a
// few times, after asking where the server is. The ID of the session is
// reported through session as soon as it is known, so that a caller can resume.
func (c *Client) UploadInPieces(ctx context.Context, r io.ReaderAt, size int64, name, resume string, session func(id string), progress func(sent, total int64)) (api.UploadResult, error) {
	var s api.UploadSession
	var err error
	if resume != "" {
		s, err = c.GetUploadSession(ctx, resume)
		if err != nil && !IsNotFound(err) {
			return api.UploadResult{}, err
		}
		if err == nil && s.Size != size {
			_ = c.DeleteUploadSession(ctx, resume)
			err = &Error{StatusCode: http.StatusNotFound}
		}
	}
	if resume == "" || err != nil {
		if s, err = c.CreateUploadSession(ctx, size, name); err != nil {
			return api.UploadResult{}, err
		}
	}
	if session != nil {
		session(s.ID)
	}
	piece := int64(api.UploadPieceMax)
	if s.PieceMax > 0 && s.PieceMax < piece {
		piece = s.PieceMax
	}
	buf := make([]byte, piece)
	off := s.Received
	if progress != nil {
		progress(off, size)
	}
	for off < size {
		n := min(piece, size-off)
		if m, err := r.ReadAt(buf[:n], off); int64(m) != n {
			if err == nil || errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return api.UploadResult{}, fmt.Errorf("reading the file: %w", err)
		}
		got, err := c.sendWithRetry(ctx, s.ID, off, buf[:n])
		if err != nil {
			return api.UploadResult{}, err
		}
		// The server may be further than this piece (a piece whose answer was
		// lost): go on from where it is.
		off = got
		if progress != nil {
			progress(off, size)
		}
	}
	return c.FinishUploadSession(ctx, s.ID)
}

// sendWithRetry sends a piece; after a failure that may have lost only the
// answer it asks where the server is and goes on from there.
func (c *Client) sendWithRetry(ctx context.Context, id string, off int64, piece []byte) (int64, error) {
	var last error
	for try := range 4 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(time.Duration(try) * 500 * time.Millisecond):
			}
		}
		s, err := c.SendUploadPiece(ctx, id, off, piece)
		if err == nil {
			return s.Received, nil
		}
		if received, ok := IsUploadOffset(err); ok {
			// Ahead of us: the piece went in. Behind us: it can't (the offset
			// is the server's); either way go on from where the server is.
			return received, nil
		}
		var ce *Error
		if errors.As(err, &ce) && ce.StatusCode < 500 && ce.StatusCode != http.StatusRequestTimeout {
			return 0, err
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		last = err
		if cur, gerr := c.GetUploadSession(ctx, id); gerr == nil && cur.Received > off {
			return cur.Received, nil
		}
	}
	return 0, last
}

// InspectWindowsUpload says what an upload is, if it is a Windows installation
// ISO. A file that isn't one is an *Error with status 422 (IsISORefused).
func (c *Client) InspectWindowsUpload(ctx context.Context, id string) (api.WindowsISO, error) {
	var out api.WindowsISO
	err := c.do(ctx, "GET", "/uploads/"+url.PathEscape(id)+"/windows", nil, &out)
	return out, err
}

// IsISORefused reports whether err says the file is not a usable ISO.
func IsISORefused(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == api.CodeISORefused
}

// CreateWindowsBox starts the build of a Windows box from an uploaded ISO.
func (c *Client) CreateWindowsBox(ctx context.Context, req api.WindowsBoxCreate) (*Operation, error) {
	return c.startOp(ctx, "POST", "/boxes/:create", req)
}
