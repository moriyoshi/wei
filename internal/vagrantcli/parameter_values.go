package vagrantcli

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// parameters is the answers of a machine's `parameter` lines as the spec holds them: text as written, an environment variable read now (an unset
// one is a problem naming the line), a file read now. Nothing in a problem repeats a value.
func (mp *mapper) parameters(m vagrantfile.Machine) map[string]string {
	out := map[string]string{}
	for _, p := range m.Parameters {
		setting := "config.vm.provider incus parameter " + p.Name
		switch {
		case p.Value != nil:
			out[p.Name] = *p.Value
		case p.FromEnv != "":
			v := mp.s.a.Getenv(p.FromEnv)
			if v == "" {
				mp.problem(p.Line, setting+" from_env", "the environment variable %s is not set (or is empty) in the environment of this command", p.FromEnv)
				continue
			}
			out[p.Name] = v
		case p.FromFile != "":
			v, err := readParameterFile(mp.proj.Dir, p.FromFile, p.Encoding)
			if err != nil {
				mp.problem(p.Line, setting+" from_file", "%v", err)
				continue
			}
			out[p.Name] = v
		}
		if v, ok := out[p.Name]; ok && len([]rune(v)) > api.MaxParameterValue {
			mp.problem(p.Line, setting, "the value is longer than %d characters", api.MaxParameterValue)
			delete(out, p.Name)
		}
	}
	return out
}

// readParameterFile reads the file that `from_file:` names: a regular file (an absolute path, or one relative to the Vagrantfile's folder) of at
// most 4 KiB. Text must be UTF-8, and one trailing line break is not part of the value; with encoding "base64" the value is the file's bytes
// as base64 text (a keystore). The message names the path, never the content.
func readParameterFile(dir, name, encoding string) (string, error) {
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	st, err := os.Stat(path)
	switch {
	case err != nil:
		return "", fmt.Errorf("can't read %s: %v", name, fileReason(err))
	case !st.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file", name)
	case st.Size() > api.MaxParameterFile:
		return "", fmt.Errorf("%s is %d bytes; a parameter's file is at most %d", name, st.Size(), api.MaxParameterFile)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("can't read %s: %v", name, fileReason(err))
	}
	defer f.Close()
	if fst, err := f.Stat(); err != nil || !fst.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, api.MaxParameterFile+1))
	if err != nil {
		return "", fmt.Errorf("can't read %s: %v", name, fileReason(err))
	}
	if len(b) > api.MaxParameterFile {
		return "", fmt.Errorf("%s is larger than %d bytes; a parameter's file is at most that", name, api.MaxParameterFile)
	}
	if encoding == "base64" {
		return base64.StdEncoding.EncodeToString(b), nil
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("%s is not UTF-8 text; give a binary file with encoding: \"base64\"", name)
	}
	v := string(b)
	if strings.HasSuffix(v, "\r\n") {
		return v[:len(v)-2], nil
	}
	return strings.TrimSuffix(v, "\n"), nil
}

// fileReason is why a file couldn't be read, without the path again.
func fileReason(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
