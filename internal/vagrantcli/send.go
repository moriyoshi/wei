package vagrantcli

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/client"
)

// prepare maps the Vagrantfile and returns it, or an error that lists every
// problem with file and line.
func (s *session) prepare(ts *targetSet, dry bool) (*mapped, error) {
	m, probs := s.mapConfig(ts.Proj, ts.Cfg, dry)
	if probs != nil {
		return nil, failf("%s\n%s", plural(len(probs), "problem", "problems")+" in the Vagrantfile; nothing was sent to the daemon:", strings.Join(probs, "\n"))
	}
	s.ui.mask.Add(m.Secrets...)
	s.lastMap = m
	return m, nil
}

// send stores the spec on the daemon, after uploading the files it refers to.
func (s *session) send(ctx context.Context, ts *targetSet, m *mapped) error {
	for _, a := range m.Archives {
		f, err := os.Open(a.Path)
		if err != nil {
			return err
		}
		res, err := s.cl.Upload(ctx, f, "application/x-tar")
		f.Close()
		if err != nil {
			return err
		}
		if string(res.ID) != a.ID {
			return fmt.Errorf("the daemon stored an upload as %s, not as %s that was expected; this is a bug", res.ID, a.ID)
		}
	}
	envView, err := s.cl.PutEnvironment(ctx, ts.Env, m.Spec)
	if err != nil {
		return err
	}
	s.sayHeldIncusConfig(envView)
	s.sayProposedPlugins(ctx, ts.Env, m.Spec.Plugins)
	// The record says which environment this folder has, and where the folder
	// is; it is made again if it was lost, and updated if the folder moved.
	if ts.Proj != nil {
		if rec, ok, _ := readRecord(ts.Proj.Dir); !ok || rec.Name != ts.Env || rec.ProjectPath != ts.Proj.Dir {
			return ts.Proj.writeRecord(ts.Env)
		}
	}
	return nil
}

// --- Translating the daemon's complaints ----------------------------------

var pointerRe = regexp.MustCompile(`^/machines/(\d+)(?:/(.*))?$`)

// fieldMessage lists the invalid fields of a 400 as Vagrantfile settings.
func (s *session) fieldMessage(ce *client.Error) string {
	var lines []string
	for _, f := range ce.Fields {
		lines = append(lines, s.describePointer(f.Pointer)+": "+s.translatePointers(f.Reason))
	}
	return "The daemon refused what the Vagrantfile asks for:\n" + strings.Join(lines, "\n")
}

var pointerInText = regexp.MustCompile(`/machines/\d+(?:/[A-Za-z0-9_.~-]+)*`)

// translatePointers replaces JSON pointers inside a message by the Vagrantfile
// settings they stand for.
func (s *session) translatePointers(text string) string {
	return pointerInText.ReplaceAllStringFunc(text, s.describePointer)
}

var machineSettings = map[string]string{
	"name": "config.vm.define", "box": "config.vm.box", "box_version": "config.vm.box_version",
	"type": "the provider's type", "hostname": "config.vm.hostname", "primary": "config.vm.define primary:",
	"autostart": "config.vm.define autostart:", "cpus": "the provider's cpus", "memory_mib": "the provider's memory",
	"disk_gib": "the provider's disk", "boot_timeout_seconds": "config.vm.boot_timeout", "ssh": "config.ssh",
	"incus_config": "the provider's config", "tailnet": "the provider's tailnet_funnel",
}

// describePointer names the Vagrantfile setting behind a JSON pointer into
// the spec that was sent, with its line when there is one.
func (s *session) describePointer(ptr string) string {
	where := "the Vagrantfile"
	if s.proj != nil {
		where = s.display(s.proj.File)
	}
	m := pointerRe.FindStringSubmatch(ptr)
	if m == nil || s.lastMap == nil {
		switch {
		case strings.HasPrefix(ptr, "/owner"):
			return where + ": the project folder's owner"
		case strings.HasPrefix(ptr, "/project_path"):
			return where + ": the project folder"
		case strings.HasPrefix(ptr, "/plugins"):
			if i, err := strconv.Atoi(strings.TrimPrefix(strings.TrimPrefix(ptr, "/plugins"), "/")); err == nil && s.lastMap != nil && i >= 0 && i < len(s.lastMap.Spec.Plugins) {
				return fmt.Sprintf("%s: config.wei.plugins (%q)", where, s.lastMap.Spec.Plugins[i].Name)
			}
			return where + ": config.wei.plugins"
		case ptr == "":
			return where
		}
		return where + ": " + ptr
	}
	idx, _ := strconv.Atoi(m[1])
	if idx >= len(s.lastMap.Machines) {
		return where + ": " + ptr
	}
	plan := s.lastMap.Machines[idx]
	machineNote := ""
	if len(s.lastMap.Machines) > 1 {
		machineNote = " (machine " + plan.Name + ")"
	}
	prefix := where
	parts := strings.Split(m[2], "/")
	field := parts[0]
	// entry is the index in the list that the pointer's second part names.
	entry := func(n int) (int, bool) {
		i, err := strconv.Atoi(i0(parts, 1))
		return i, err == nil && i >= 0 && i < n
	}
	switch field {
	case "networks":
		if k, ok := entry(len(plan.netSrc)); ok && plan.netSrc[k] < len(plan.Cfg.Networks) {
			n := plan.Cfg.Networks[plan.netSrc[k]]
			return fmt.Sprintf("%s:%d: config.vm.network %q%s (%s)", prefix, n.Line, n.Kind, machineNote, settingName(i0(parts, 2)))
		}
	case "synced_folders":
		if k, ok := entry(len(plan.folderSrc)); ok && plan.folderSrc[k] < len(plan.Cfg.Folders) {
			f := plan.Cfg.Folders[plan.folderSrc[k]]
			return fmt.Sprintf("%s:%d: config.vm.synced_folder %q%s (%s)", prefix, f.Line, f.Host, machineNote, settingName(i0(parts, 2)))
		}
	case "provisioners":
		if k, ok := entry(len(plan.provSrc)); ok {
			p := plan.provSrc[k]
			return fmt.Sprintf("%s:%d: config.vm.provision %q%s (%s)", prefix, p.Line, p.Type, machineNote, settingName(i0(parts, 2)))
		}
	case "parameters":
		name := i0(parts, 1)
		if name == "" {
			return prefix + ": the provider's parameters" + machineNote
		}
		if line, ok := parameterLine(plan.Cfg, name); ok {
			return fmt.Sprintf("%s:%d: i.parameter %q%s", prefix, line, name, machineNote)
		}
		return fmt.Sprintf("%s: the parameter %q (given with -P or asked for)%s", prefix, name, machineNote)
	case "ssh":
		return fmt.Sprintf("%s: config.ssh.%s%s", prefix, strings.NewReplacer("user", "username").Replace(i0(parts, 1)), machineNote)
	case "incus_config":
		return fmt.Sprintf("%s: the provider's config[%q]%s", prefix, i0(parts, 1), machineNote)
	}
	if what, ok := machineSettings[field]; ok {
		return prefix + ": " + what + machineNote
	}
	return prefix + ": " + ptr + machineNote
}

func i0(parts []string, i int) string {
	if i < len(parts) {
		return parts[i]
	}
	return ""
}

func settingName(field string) string {
	switch field {
	case "script":
		return "inline or path"
	case "sensitive_env":
		return "sensitive"
	case "":
		return "this entry"
	}
	return field
}
