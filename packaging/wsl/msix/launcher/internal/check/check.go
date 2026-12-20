package check

import (
	"os"
	"path/filepath"
)

const ImageName = "wei.wsl"

func ImagePresent(executable string) bool {
	if executable == "" {
		return false
	}
	info, err := os.Lstat(filepath.Join(filepath.Dir(executable), ImageName))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
