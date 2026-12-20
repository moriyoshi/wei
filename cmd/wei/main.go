// Command wei is the Vagrant-compatible command line of
// wei: it evaluates the Vagrantfile and has the daemon do the work.
// It names itself after the file it was started as, so a link called `vagrant`
// shows `vagrant` in its messages.
package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/moriyoshi/wei/internal/vagrantcli"
)

func main() {
	// The program handles Ctrl-C itself: it cancels the operation first.
	os.Exit(vagrantcli.New(filepath.Base(os.Args[0])).Run(context.Background(), os.Args[1:]))
}
