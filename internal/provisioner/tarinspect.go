package provisioner

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// maxTarEntries bounds how much of an upload is read to classify it.
const maxTarEntries = 1_000_000

// InspectTar classifies an upload for the agent's file transfer: a lone
// regular file is sent as a file; a tree with one top-level directory is sent
// as that directory (so the destination names or contains it, as with cp -r);
// anything else is unpacked into the destination.
func InspectTar(r io.Reader) (kind string, contents bool, err error) {
	tr := tar.NewReader(r)
	var entries, real int
	var firstRegular bool
	tops := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", false, fmt.Errorf("the upload is not a tar archive: %w", err)
		}
		if entries++; entries > maxTarEntries {
			return "", false, errors.New("the upload has too many entries")
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." {
			continue
		}
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return "", false, fmt.Errorf("the upload contains an unsafe path %q", h.Name)
		}
		top, _, nested := strings.Cut(name, "/")
		tops[top] = true
		if real++; real == 1 {
			firstRegular = h.Typeflag == tar.TypeReg && !nested
		}
	}
	switch {
	case len(tops) == 0:
		return "", false, errors.New("the upload is empty")
	case real == 1 && firstRegular:
		return agentapi.KindFile, false, nil
	case len(tops) == 1:
		return agentapi.KindDir, false, nil
	}
	return agentapi.KindDir, true, nil
}
