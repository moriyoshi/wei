//go:build windows

package incustest

import "github.com/moriyoshi/wei/internal/incus"

func (f *Fake) runSeal(string, incus.ExecSpec, incus.ExecIO) (int, bool) { return 0, false }
