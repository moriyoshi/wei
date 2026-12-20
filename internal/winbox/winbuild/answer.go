package winbuild

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/isowrite"
)

//go:embed files/*
var embedded embed.FS

// DiscLabel is the volume label of the small disc; build.ps1 and the answer
// file find the disc by it.
const DiscLabel = "PROVISION"

// AnswerParams is what the answer files are made from. Every text is escaped
// for XML by Answer; none is put in a script.
type AnswerParams struct {
	// Language is the Windows language tag of the ISO ("en-US").
	Language string
	// ImageIndex is the number of the edition in install.wim.
	ImageIndex string
	// Password is the build password of the built-in Administrator.
	Password string
	// ProductKey is empty for an evaluation edition.
	ProductKey string
	// VirtioOS is the folder of the virtio-win disc with the drivers for
	// this Windows ("2k25").
	VirtioOS string
	// WinFspName and WinFspSHA256 are the installer on the disc and its hash.
	WinFspName   string
	WinFspSHA256 string
	WinFsp       []byte
}

var (
	langRe  = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8}){0,3}$`)
	indexRe = regexp.MustCompile(`^[0-9]{1,3}$`)
	osDirRe = regexp.MustCompile(`^2k[0-9]{2}$`)
	msiRe   = regexp.MustCompile(`^winfsp-[0-9][0-9A-Za-z.\-]{0,40}\.msi$`)
)

// DefaultLanguage is used when the ISO names none that Windows would accept.
const DefaultLanguage = "en-US"

// Language chooses the language of the installation: the ISO's default
// language when it is a plain language tag, else en-US. The tag comes from an
// untrusted file and ends up in an answer file, so it is checked here and
// escaped again there.
func Language(d api.WindowsISO) string {
	if langRe.MatchString(d.DefaultLanguage) {
		return d.DefaultLanguage
	}
	return DefaultLanguage
}

// VirtioOSDir names the folder of the virtio-win disc that has the drivers for
// the Windows on the ISO, or says that this version has none.
func VirtioOSDir(d api.WindowsISO) (string, error) {
	p := d.Product + " " + d.Version
	switch {
	case strings.Contains(p, "2025"):
		return "2k25", nil
	case strings.Contains(p, "2022"):
		return "2k22", nil
	}
	return "", fmt.Errorf("no virtio drivers are known for %q (Windows Server 2025 and 2022 are supported)", strings.TrimSpace(d.Product))
}

func escape(s string) (string, error) {
	var b bytes.Buffer
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return "", err
	}
	return b.String(), nil
}

func render(name string, data any) ([]byte, error) {
	src, err := embedded.ReadFile("files/" + name)
	if err != nil {
		return nil, err
	}
	t, err := template.New(name).Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Answer makes the files of the small disc: Autounattend.xml at the root, and
// the scripts and the WinFsp installer. Line endings are CRLF for the scripts,
// as Windows tools expect.
func Answer(p AnswerParams) ([]isowrite.File, error) {
	if !langRe.MatchString(p.Language) {
		return nil, fmt.Errorf("bad language tag %q", p.Language)
	}
	if !indexRe.MatchString(p.ImageIndex) {
		return nil, fmt.Errorf("bad edition number %q", p.ImageIndex)
	}
	if !osDirRe.MatchString(p.VirtioOS) {
		return nil, fmt.Errorf("bad driver folder %q", p.VirtioOS)
	}
	if !msiRe.MatchString(p.WinFspName) {
		return nil, fmt.Errorf("bad installer name %q", p.WinFspName)
	}
	if len(p.WinFspSHA256) != 64 || strings.Trim(p.WinFspSHA256, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("bad installer hash")
	}
	if len(p.Password) < 16 {
		return nil, fmt.Errorf("the build password is too short")
	}
	data := map[string]string{}
	for k, v := range map[string]string{"Language": p.Language, "ImageIndex": p.ImageIndex, "Password": p.Password, "ProductKey": p.ProductKey} {
		e, err := escape(v)
		if err != nil {
			return nil, err
		}
		data[k] = e
	}
	unattend, err := render("autounattend.xml.tmpl", data)
	if err != nil {
		return nil, err
	}
	oobe, err := render("oobe-unattend.xml.tmpl", data)
	if err != nil {
		return nil, err
	}
	build, err := embedded.ReadFile("files/build.ps1")
	if err != nil {
		return nil, err
	}
	build = []byte(strings.ReplaceAll(string(build), "@VIRTIOOS@", p.VirtioOS))
	setup, err := embedded.ReadFile("files/SetupComplete.cmd")
	if err != nil {
		return nil, err
	}
	return []isowrite.File{
		{Name: "Autounattend.xml", Data: unattend},
		{Name: p.WinFspName, Data: p.WinFsp},
		{Name: "provision/build.ps1", Data: crlf(build)},
		{Name: "provision/SetupComplete.cmd", Data: crlf(setup)},
		{Name: "provision/oobe-unattend.xml", Data: oobe},
		{Name: "provision/winfsp.sha256", Data: []byte(p.WinFspSHA256 + "\r\n")},
	}, nil
}

// CheckScript is the script that the host runs in the finished build machine
// to look for copies of the secrets.
func CheckScript() []byte {
	b, err := embedded.ReadFile("files/check.ps1")
	if err != nil {
		panic(err)
	}
	return crlf(b)
}

func crlf(b []byte) []byte {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	return []byte(strings.ReplaceAll(s, "\n", "\r\n"))
}

// NewPassword makes the build password: 28 random letters and digits with at
// least one of each of upper case, lower case and digit (Windows' complexity
// rule). It is random for each build and exists only in the build.
func NewPassword() (string, error) {
	const (
		lower  = "abcdefghijklmnopqrstuvwxyz"
		upper  = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		digits = "0123456789"
	)
	all := lower + upper + digits
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	for {
		b := make([]byte, 28)
		for i := range b {
			c, err := pick(all)
			if err != nil {
				return "", err
			}
			b[i] = c
		}
		s := string(b)
		if strings.ContainsAny(s, lower) && strings.ContainsAny(s, upper) && strings.ContainsAny(s, digits) {
			return s, nil
		}
	}
}

// discTime is the time stamp of every entry of the small disc, fixed so that
// the same input gives the same disc.
var discTime = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

// WriteDisc writes the small disc.
func WriteDisc(w io.Writer, files []isowrite.File) error {
	return isowrite.Write(w, DiscLabel, files, discTime)
}
