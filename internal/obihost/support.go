package obihost

import (
	"fmt"
	"os"
	"os/user"
	"runtime"
	"strings"

	"github.com/moriyoshi/wei/internal/obi"
)

// HostSupport says why this computer can't run OBI for containers, in words, "" when it can: the kernel and BTF (internal/obi), cgroup v2, the three
// util-linux programs, the OBI file and the user it runs as.
func HostSupport(program, userName string) string {
	rel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	_, btfErr := os.Stat(obi.BTFPath)
	if reason := obi.Check(obi.Probe{OS: runtime.GOOS, Release: strings.TrimSpace(string(rel)), Machine: runtime.GOARCH, HasBTF: btfErr == nil, Root: os.Geteuid() == 0}, obi.Arch(runtime.GOARCH)); reason != "" {
		return reason
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		return "the host does not use cgroup v2 (Incus's lxc.payload.<name> cgroups are how the helper checks an instance)"
	}
	if _, err := FindTools(); err != nil {
		return err.Error()
	}
	if st, err := os.Stat(program); err != nil || !st.Mode().IsRegular() || st.Size() < obi.MinSize {
		return fmt.Sprintf("OBI is not at %s (the package wei-obi installs it)", program)
	}
	if _, err := user.Lookup(userName); err != nil {
		return fmt.Sprintf("the user %s does not exist (the package wei-obi creates it)", userName)
	}
	return ""
}
