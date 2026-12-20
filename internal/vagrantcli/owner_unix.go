package vagrantcli

import (
	"io/fs"
	"os"
	"syscall"
)

func ownerIDs(st fs.FileInfo) (uid, gid int) {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(s.Uid), int(s.Gid)
	}
	return os.Geteuid(), os.Getegid()
}
