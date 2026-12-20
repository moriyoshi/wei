package vagrantcli

import (
	"bufio"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/box"
)

// boxCreate is `box create --iso FILE`: a Windows box from an installation
// ISO. The file is opened with the caller's rights and sent in pieces through
// the upload sessions of the API, so nothing else on the host needs to read it.
func (s *session) boxCreate(sp *BoxCreateCmd) error {
	path := sp.ISO
	if path == "" {
		return usagef("box create needs --iso FILE, a Windows installation ISO")
	}
	disk := 0
	if v := sp.Disk; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 32 {
			return failf("--disk takes a size in GiB, 32 or more.")
		}
		disk = n
	}
	f, err := os.Open(path)
	if err != nil {
		return failf("can't read the ISO: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return failf("%s isn't a regular file.", path)
	}
	if st.Size() == 0 {
		return failf("%s is empty.", path)
	}

	// The key is read first, from a file, so that a bad path doesn't cost an upload.
	key := ""
	if kf := sp.KeyFile; kf != "" {
		b, err := os.ReadFile(kf)
		if err != nil {
			return failf("can't read the key file: %v", err)
		}
		key = strings.TrimSpace(string(b))
		if key == "" {
			return failf("the key file %s is empty.", kf)
		}
		s.ui.mask.Add(key)
	}

	s.ui.Info("", fmt.Sprintf("Sending %s (%s) to the daemon...", filepath.Base(path), humanBytes(st.Size())))
	lastPct := -1
	res, err := s.cl.UploadInPieces(s.ctx, f, st.Size(), filepath.Base(path), "", nil, func(sent, total int64) {
		pct := int(sent * 100 / total)
		if pct/10 != lastPct/10 || sent == total {
			lastPct = pct
			s.ui.Detail("", fmt.Sprintf("%d%% (%s of %s)", pct, humanBytes(sent), humanBytes(total)), false)
		}
	})
	if err != nil {
		return err
	}

	disc, err := s.cl.InspectWindowsUpload(s.ctx, string(res.ID))
	if client.IsISORefused(err) {
		var ce *client.Error
		_ = errors.As(err, &ce)
		return failf("%s can't be used: %s.", filepath.Base(path), strings.TrimSuffix(ce.Message, "."))
	}
	if err != nil {
		return err
	}
	s.ui.Info("", fmt.Sprintf("%s, version %s; languages: %s.", disc.Product, disc.Version, strings.Join(disc.Languages, ", ")))
	for _, e := range disc.Editions {
		kind := "needs a product key"
		if e.Evaluation {
			kind = "evaluation, no key"
		}
		s.ui.Detail("", fmt.Sprintf("%s) %s (%s, %s)", e.ID, e.Name, e.Architecture, kind), false)
	}

	ed, err := s.pickEdition(sp, disc)
	if err != nil {
		return err
	}
	name := sp.Name
	if name == "" {
		name = defaultBoxName(ed.Name)
	}
	if err := box.CheckName(name); err != nil {
		return failf("%v", err)
	}
	switch {
	case ed.Evaluation && key != "":
		return failf("The edition %q is an evaluation: it takes no product key. Leave out --key-file.", ed.Name)
	case !ed.Evaluation && key == "":
		if !s.interactive() {
			return failf("The edition %q needs a product key, and there is no terminal to ask on. Put the key in a file and give it with --key-file FILE.", ed.Name)
		}
		s.ui.Prompt("Product key (not shown): ")
		k, err := s.a.ReadSecret(s.a.Stdin)
		s.ui.Prompt("\n")
		if err != nil || strings.TrimSpace(k) == "" {
			return failf("No product key was entered.")
		}
		key = strings.TrimSpace(k)
		s.ui.mask.Add(key)
	}

	lic, ok := disc.Licence(ed.LicenceSHA256)
	if !ok {
		return failf("The daemon returned no licence text for this edition; nothing was started.")
	}
	s.ui.Say("")
	s.ui.Say("Licence terms of this edition, as they are on the ISO (the full terms: " + disc.TermsURL + "):")
	s.ui.Say("")
	for _, l := range strings.Split(strings.TrimRight(lic.Text, "\n"), "\n") {
		s.ui.Say("    " + l)
	}
	s.ui.Say("")
	s.ui.Say("SHA-256 of this text: " + lic.SHA256)
	if sp.AcceptLicence || sp.AcceptLicense {
		s.ui.Info("", "You accepted the licence terms with --accept-licence.")
	} else {
		if !s.interactive() {
			return failf("The licence terms must be accepted, and there is no terminal to ask on. Read them above and use --accept-licence to accept.")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), "Do you accept these terms and the full terms at "+disc.TermsURL+"? [y/N] ")
		if err != nil {
			return err
		}
		if !ok {
			return &exitError{Code: 1, Msg: "The licence terms were not accepted; nothing was done."}
		}
	}

	req := api.WindowsBoxCreate{Upload: res.ID, Edition: ed.ID, Name: api.BoxName(name), ProductKey: key, DiskGiB: disk,
		AcceptLicence: true, LicenceSHA256: lic.SHA256, KeepISO: sp.KeepISO, FetchDrivers: sp.FetchDrivers}
	s.ui.Info("", fmt.Sprintf("Creating the box '%s' (this takes a long time)...", name))
	start := func() (*clientOp, error) {
		op, err := s.cl.CreateWindowsBox(s.ctx, req)
		var ce *client.Error
		if err != nil && !req.FetchDrivers && errors.As(err, &ce) && ce.StatusCode == http.StatusBadRequest && hasField(ce.Fields, "/fetch_drivers") {
			if !s.interactive() {
				return nil, failf("%s Use --fetch-drivers to agree to the download.", ce.Message)
			}
			ok, cerr := s.confirm(bufio.NewReader(s.a.Stdin), ce.Message+"\nDownload them now? [y/N] ")
			if cerr != nil {
				return nil, cerr
			}
			if !ok {
				return nil, &exitError{Code: 1, Msg: "The drivers were not downloaded; nothing was done."}
			}
			req.FetchDrivers = true
			return s.cl.CreateWindowsBox(s.ctx, req)
		}
		return op, err
	}
	if _, err := s.runOp(start, nil); err != nil {
		return err
	}
	s.ui.Info("", fmt.Sprintf("Successfully created the box '%s'", name))
	return nil
}

func (s *session) pickEdition(sp *BoxCreateCmd, disc api.WindowsISO) (api.WindowsEdition, error) {
	want := strings.TrimSpace(sp.Edition)
	if want != "" {
		var hits []api.WindowsEdition
		for _, e := range disc.Editions {
			if e.ID == want || strings.EqualFold(e.Name, want) || strings.EqualFold(e.EditionID, want) {
				return e, nil
			}
			if strings.Contains(strings.ToLower(e.Name), strings.ToLower(want)) {
				hits = append(hits, e)
			}
		}
		if len(hits) == 1 {
			return hits[0], nil
		}
		return api.WindowsEdition{}, failf("--edition %q doesn't pick one edition of this ISO; use the number or the full name of one listed above.", want)
	}
	if len(disc.Editions) == 1 {
		return disc.Editions[0], nil
	}
	if !s.interactive() {
		return api.WindowsEdition{}, failf("This ISO has %d editions; choose one with --edition NUMBER.", len(disc.Editions))
	}
	s.ui.Prompt("Edition number: ")
	line, _ := bufio.NewReader(s.a.Stdin).ReadString('\n')
	line = strings.TrimSpace(line)
	for _, e := range disc.Editions {
		if e.ID == line {
			return e, nil
		}
	}
	return api.WindowsEdition{}, failf("No edition was chosen.")
}

var nameJunk = regexp.MustCompile(`[^a-z0-9]+`)

// defaultBoxName is "windows-server-2025-standard-evaluation" from an
// edition's name.
func defaultBoxName(edition string) string {
	n := strings.Trim(nameJunk.ReplaceAllString(strings.ToLower(edition), "-"), "-")
	n = strings.TrimSuffix(n, "-desktop-experience")
	if n == "" {
		n = "windows"
	}
	return n
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func hasField(f api.FieldErrors, pointer string) bool {
	for _, e := range f {
		if e.Pointer == pointer {
			return true
		}
	}
	return false
}
