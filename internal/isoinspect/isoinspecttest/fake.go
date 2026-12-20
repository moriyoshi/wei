// Package isoinspecttest is the fake inspector of the fake engine and the
// tests: a file that starts with Magic is a Windows installation ISO with two
// editions, anything else is refused as a real inspection refuses a file that
// isn't one. The shipped daemon must not link it (scripts/check-release.sh).
package isoinspecttest

import (
	"bytes"
	"context"
	"io"
	"os"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/isoinspect"
)

// Magic starts the content of a fake Windows ISO.
const Magic = "FAKE-WINDOWS-ISO"

// LicenceText is the text the fake ISO carries.
const LicenceText = "FAKE LICENCE TERMS\n\nThese are not Microsoft's terms. They exist so that the box to tick has something to show.\n"

// Disc is what the fake inspection returns for a fake ISO.
func Disc() *api.WindowsISO {
	sum := isoinspect.TextSHA256(LicenceText)
	return &api.WindowsISO{
		Product: "Windows Server 2025 (fake)", Version: "10.0.26100.1", Languages: []string{"en-US"}, DefaultLanguage: "en-US",
		TermsURL: api.WindowsTermsURL,
		Editions: []api.WindowsEdition{
			{ID: "1", Name: "Windows Server 2025 Standard Evaluation (Desktop Experience)", EditionID: "ServerStandardEval", Architecture: "x64", Evaluation: true, LicenceSHA256: sum},
			{ID: "2", Name: "Windows Server 2025 Standard (Desktop Experience)", EditionID: "ServerStandard", Architecture: "x64", LicenceSHA256: sum},
		},
		Licences: []api.WindowsLicence{{SHA256: sum, Text: LicenceText}},
	}
}

// Run is isoinspect.Inspector.Run for the fake.
func Run(_ context.Context, f *os.File, size int64) (*api.WindowsISO, error) {
	head := make([]byte, len(Magic))
	if _, err := io.ReadFull(io.NewSectionReader(f, 0, size), head); err != nil || !bytes.Equal(head, []byte(Magic)) {
		return nil, &isoinspect.Refused{Message: "not a Windows installation disc"}
	}
	return Disc(), nil
}
