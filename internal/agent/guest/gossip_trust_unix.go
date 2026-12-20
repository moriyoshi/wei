//go:build !windows

package guest

import (
	"path/filepath"
)

// envCAInSystemTrust says whether the machine's system trust store has the root of the environment CA that the agent put there (the trust files named
// `wei-env-*` in the directories of caFamilies; the files are public, so any account can look). root is the directory that stands for / (tests; "" is the system).
func envCAInSystemTrust(root, rootPEM string) bool {
	want := rootCerts(rootPEM)
	var files []string
	for _, f := range caFamilies {
		m, _ := filepath.Glob(filepath.Join(root, f.dir, "wei-env-*"+f.ext))
		files = append(files, m...)
	}
	return anchorsHaveAll(files, want)
}
