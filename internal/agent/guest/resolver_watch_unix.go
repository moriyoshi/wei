//go:build !windows

package guest

import "path/filepath"

func (p *unixPointer) watchTargets() map[string][]string {
	t := map[string][]string{}
	add := func(file string) {
		if file == "" {
			return
		}
		d := filepath.Dir(file)
		t[d] = append(t[d], filepath.Base(file))
	}
	add(p.conf)
	add(p.dropInPath())
	add(p.delegatePath())
	if p.nmDir != "" {
		add(p.nmDropInPath())
	}
	add(p.dhcpcdConf)
	return t
}
