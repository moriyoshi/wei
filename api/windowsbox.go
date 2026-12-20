package api

import (
	"encoding/json"
	"strings"
	"time"
)

// Uploads in pieces and Windows boxes made from an installation ISO. See
// .agents/docs/design/windows-boxes.md.

// UploadPieceMax is the most bytes one piece of an upload in pieces may have.
const UploadPieceMax = 16 << 20

// WindowsTermsURL is where the full licence terms of Windows are.
const WindowsTermsURL = "https://aka.ms/useterms"

// UploadSessionCreate is the body of POST /uploads/sessions.
type UploadSessionCreate struct {
	// Size is the size of the whole file, in bytes.
	Size int64 `json:"size" api:"required,min=1"`
	// Name is the file's name, for people (not used as a path).
	Name string `json:"name,omitempty" api:"maxlen=255,pattern=printable"`
}

// UploadSession is an upload in pieces.
type UploadSession struct {
	ID string `json:"id"`
	// Size is the declared size of the file.
	Size int64 `json:"size"`
	// Received is how many bytes the daemon has: the next piece starts there.
	Received int64 `json:"received"`
	// PieceMax is the most bytes a piece may have.
	PieceMax  int64     `json:"piece_max"`
	Name      string    `json:"name,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// WindowsLicence is the licence text of an edition.
type WindowsLicence struct {
	// SHA256 is the hash of Text as UTF-8. A box is created only with the hash of the text that was shown.
	SHA256 string `json:"sha256"`
	Text   string `json:"text"`
}

// WindowsEdition is one edition on an installation ISO.
type WindowsEdition struct {
	// ID is what the edition is chosen by in WindowsBoxCreate ("1", "2", ...).
	ID           string `json:"id"`
	Name         string `json:"name"`
	EditionID    string `json:"edition_id,omitempty"`
	Architecture string `json:"architecture"`
	Evaluation   bool   `json:"evaluation"`
	// LicenceSHA256 says which of WindowsISO.Licences applies.
	LicenceSHA256 string `json:"licence_sha256"`
}

// WindowsISO is what an uploaded file is, if it is a Windows installation ISO.
type WindowsISO struct {
	Product         string           `json:"product"`
	Version         string           `json:"version"`
	Languages       []string         `json:"languages"`
	DefaultLanguage string           `json:"default_language,omitempty"`
	Editions        []WindowsEdition `json:"editions"`
	Licences        []WindowsLicence `json:"licences"`
	// TermsURL is the link to the full terms.
	TermsURL string `json:"terms_url"`
}

// Edition returns the edition with the given ID.
func (w WindowsISO) Edition(id string) (WindowsEdition, bool) {
	for _, e := range w.Editions {
		if e.ID == id {
			return e, true
		}
	}
	return WindowsEdition{}, false
}

// Licence returns the licence with the given hash.
func (w WindowsISO) Licence(sha string) (WindowsLicence, bool) {
	for _, l := range w.Licences {
		if l.SHA256 == sha {
			return l, true
		}
	}
	return WindowsLicence{}, false
}

// WindowsBoxCreate is the body of POST /boxes/:create.
type WindowsBoxCreate struct {
	Upload  UploadID `json:"upload" api:"required"`
	Edition string   `json:"edition" api:"required,minlen=1,maxlen=16,pattern=printable"`
	Name    BoxName  `json:"name" api:"required,minlen=1,maxlen=255"`
	// ProductKey is required for an edition that isn't an evaluation, and
	// refused for one that is. It is never stored, logged or returned.
	ProductKey string `json:"product_key,omitempty" api:"maxlen=64,pattern=printable"`
	DiskGiB    int    `json:"disk_gib,omitempty" api:"min=32,max=1048576"`
	// AcceptLicence must be true: the person has read the terms.
	AcceptLicence bool `json:"accept_licence"`
	// LicenceSHA256 is the hash of the licence text that was shown.
	LicenceSHA256 string `json:"licence_sha256,omitempty" api:"pattern=sha256"`
	// KeepISO keeps the uploaded file after a successful build; by default it is deleted.
	KeepISO bool `json:"keep_iso,omitempty"`
	// FetchDrivers agrees that the daemon downloads the virtio-win drivers and
	// WinFsp from their makers when they aren't on this computer yet.
	FetchDrivers bool `json:"fetch_drivers,omitempty"`
}

// Redacted returns the request as it may be stored and shown: without the
// product key.
func (r WindowsBoxCreate) Redacted() WindowsBoxCreate {
	if r.ProductKey != "" {
		r.ProductKey = RedactedValue
	}
	return r
}

// String hides the product key, so that a request printed by mistake (%v,
// %+v, a log line) doesn't carry it.
func (r WindowsBoxCreate) String() string {
	b, _ := json.Marshal(r.Redacted())
	return string(b)
}

// GoString is String, for %#v.
func (r WindowsBoxCreate) GoString() string { return r.String() }

func (r *WindowsBoxCreate) validate(c *collector) {
	if r.ProductKey != "" && strings.TrimSpace(r.ProductKey) != r.ProductKey {
		c.add("/product_key", "must not start or end with whitespace")
	}
	if !r.AcceptLicence {
		c.add("/accept_licence", "the licence terms must be accepted (true)")
	}
	if r.AcceptLicence && r.LicenceSHA256 == "" {
		c.add("/licence_sha256", "required: the hash of the licence text that was shown")
	}
}

// DefaultWindowsDiskGiB is the disk size of a Windows box when none is asked for.
const DefaultWindowsDiskGiB = 64
