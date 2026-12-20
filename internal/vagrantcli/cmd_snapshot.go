package vagrantcli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// SnapshotCmd is `snapshot`. With a machine name the subcommands act on that
// machine; without one, on every machine of the project at the same moment.
type SnapshotCmd struct {
	Save    SnapshotSaveCmd    `cmd:"" help:"Saves a snapshot: [machine] NAME."`
	Restore SnapshotRestoreCmd `cmd:"" help:"Restores a snapshot: [machine] NAME."`
	List    SnapshotListCmd    `cmd:"" help:"Lists the snapshots: [machine]."`
	Delete  SnapshotDeleteCmd  `cmd:"" help:"Deletes a snapshot: [machine] NAME."`
	Push    SnapshotPushCmd    `cmd:"" help:"Saves a snapshot to restore later with pop: [machine]."`
	Pop     SnapshotPopCmd     `cmd:"" help:"Restores the newest pushed snapshot and deletes it: [machine]."`
}

// snapNameArgs are the arguments of the subcommands that take a snapshot name.
type snapNameArgs struct {
	Args []string `arg:"" optional:"" name:"name" help:"The snapshot's name, with a machine name before it for that machine only."`
}

// snapMachineArgs are the arguments of the subcommands that take no name.
type snapMachineArgs struct {
	Args []string `arg:"" optional:"" name:"machine" help:"A machine name, for that machine only."`
}

type SnapshotSaveCmd struct {
	snapNameArgs
	Force bool `short:"f" help:"Replace a snapshot with the same name."`
}

func (c *SnapshotSaveCmd) Run(s *session) error {
	return s.snapshot("save", c.Args, snapOpts{force: c.Force})
}

type SnapshotRestoreCmd struct {
	snapNameArgs
	provisionSwitch
	Start *bool `negatable:"" help:"Start the machine afterwards (the default)."`
}

func (c *SnapshotRestoreCmd) Run(s *session) error {
	return s.snapshot("restore", c.Args, snapOpts{provision: c.Provision, start: c.Start})
}

type SnapshotListCmd struct{ snapMachineArgs }

func (c *SnapshotListCmd) Run(s *session) error { return s.snapshot("list", c.Args, snapOpts{}) }

type SnapshotDeleteCmd struct{ snapNameArgs }

func (c *SnapshotDeleteCmd) Run(s *session) error { return s.snapshot("delete", c.Args, snapOpts{}) }

type SnapshotPushCmd struct{ snapMachineArgs }

func (c *SnapshotPushCmd) Run(s *session) error { return s.snapshot("push", c.Args, snapOpts{}) }

type SnapshotPopCmd struct {
	snapMachineArgs
	provisionSwitch
	Delete *bool `negatable:"" help:"Delete the snapshot after restoring it (the default)."`
	Start  *bool `negatable:"" help:"Start the machine afterwards (the default)."`
}

func (c *SnapshotPopCmd) Run(s *session) error {
	return s.snapshot("pop", c.Args, snapOpts{provision: c.Provision, start: c.Start, del: c.Delete})
}

// snapOpts are the options of the snapshot subcommands that have any.
type snapOpts struct {
	force     bool
	provision *bool
	start     *bool
	del       *bool
}

const pushPrefix = "push_"

func (s *session) snapshot(sub string, args []string, sp snapOpts) error {
	needName := sub == "save" || sub == "restore" || sub == "delete"
	var vm, name string
	switch {
	case needName && len(args) == 1:
		name = args[0]
	case needName && len(args) == 2:
		vm, name = args[0], args[1]
	case needName:
		return usagef("snapshot %s takes a snapshot name, and before it a machine name if you want one machine only", sub)
	case len(args) == 1:
		vm = args[0]
	case len(args) > 1:
		return usagef("snapshot %s takes at most a machine name", sub)
	}
	if name != "" {
		if !api.ValidName(name) || strings.HasPrefix(name, api.SnapshotTempPrefix) {
			return failf("%q can't be a snapshot name: use letters, digits, '.', '_' and '-', up to 63 characters, not starting with %s.", name, api.SnapshotTempPrefix)
		}
	}
	var machines []string
	if vm != "" {
		machines = []string{vm}
	}
	ts, err := s.targets(targetSpec{mode: allMachines, needsIncus: sub != "list"}, machines)
	if err != nil {
		return err
	}
	// Without a machine, the environment's snapshots cover every machine that exists.
	perMachine := vm != ""
	var created []string
	for _, mi := range ts.Selected {
		if mi.created() {
			created = append(created, mi.Name)
		} else if perMachine {
			s.ui.Info(mi.Name, "The machine isn't created. Moving on...")
		}
	}
	if len(created) == 0 {
		return failf("No machine is created, so there is nothing to snapshot. Run `%s up` first.", s.a.Prog)
	}
	switch sub {
	case "save":
		return s.snapSave(ts, perMachine, created, name, sp.force, "snapshot_save")
	case "restore":
		req, err := provisionFlags(sp.provision, nil, api.ProvisionAuto)
		if err != nil {
			return err
		}
		start := sp.start == nil || *sp.start
		return s.snapRestore(ts, perMachine, created, name, req.mode, start, "snapshot_restore")
	case "delete":
		return s.snapDelete(ts, perMachine, created, name, "snapshot_delete")
	case "list":
		return s.snapList(ts, perMachine, created)
	case "push":
		var b [2]byte
		_, _ = rand.Read(b[:])
		n := fmt.Sprintf("%s%d_%s", pushPrefix, s.a.Now().Unix(), hex.EncodeToString(b[:]))
		if err := s.snapSave(ts, perMachine, created, n, false, "snapshot_push"); err != nil {
			return err
		}
		s.ui.Say("Pushed " + n)
		return nil
	default:
		return s.snapPop(ts, sp, perMachine, created)
	}
}

func (s *session) snapSave(ts *targetSet, perMachine bool, created []string, name string, force bool, action string) error {
	if err := s.fireCommand(ts, "before", action); err != nil {
		return err
	}
	if err := s.fireFor(ts, nil, "before", action, created); err != nil {
		return err
	}
	for _, m := range s.snapTargets(perMachine, created) {
		m := m
		if m == "" {
			req := api.NewEnvSnapshotSaveRequest()
			req.Force = force
			if _, err := s.runOp(func() (*clientOp, error) { return s.cl.SaveEnvironmentSnapshot(s.ctx, ts.Env, name, &req) }, nil); err != nil {
				return err
			}
			continue
		}
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.SaveSnapshot(s.ctx, ts.Env, m, name, force) }, nil); err != nil {
			return err
		}
	}
	if err := s.fireFor(ts, nil, "after", action, created); err != nil {
		return err
	}
	return s.fireCommand(ts, "after", action)
}

// snapTargets is "" for the environment as a whole, or each machine.
func (s *session) snapTargets(perMachine bool, created []string) []string {
	if perMachine {
		return created
	}
	return []string{""}
}

func (s *session) snapRestore(ts *targetSet, perMachine bool, created []string, name string, mode api.ProvisionMode, start bool, action string) error {
	if err := s.fireCommand(ts, "before", action); err != nil {
		return err
	}
	if err := s.fireFor(ts, nil, "before", action, created); err != nil {
		return err
	}
	for _, m := range s.snapTargets(perMachine, created) {
		m := m
		if m == "" {
			req := api.NewEnvSnapshotRestoreRequest()
			req.Start, req.Provision = start, mode
			if _, err := s.runOp(func() (*clientOp, error) { return s.cl.RestoreEnvironmentSnapshot(s.ctx, ts.Env, name, &req) }, nil); err != nil {
				return err
			}
			continue
		}
		req := api.NewSnapshotRestoreRequest()
		req.Start, req.Provision = start, mode
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.RestoreSnapshot(s.ctx, ts.Env, m, name, &req) }, nil); err != nil {
			return err
		}
	}
	if err := s.fireFor(ts, nil, "after", action, created); err != nil {
		return err
	}
	return s.fireCommand(ts, "after", action)
}

func (s *session) snapDelete(ts *targetSet, perMachine bool, created []string, name string, action string) error {
	if err := s.fireCommand(ts, "before", action); err != nil {
		return err
	}
	if err := s.fireFor(ts, nil, "before", action, created); err != nil {
		return err
	}
	for _, m := range s.snapTargets(perMachine, created) {
		m := m
		if m == "" {
			if _, err := s.runOp(func() (*clientOp, error) { return s.cl.DeleteEnvironmentSnapshot(s.ctx, ts.Env, name) }, nil); err != nil {
				return err
			}
			continue
		}
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.DeleteSnapshot(s.ctx, ts.Env, m, name) }, nil); err != nil {
			return err
		}
	}
	if err := s.fireFor(ts, nil, "after", action, created); err != nil {
		return err
	}
	return s.fireCommand(ts, "after", action)
}

func (s *session) snapList(ts *targetSet, perMachine bool, created []string) error {
	if !perMachine {
		list, err := s.cl.ListEnvironmentSnapshots(s.ctx, ts.Env)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			s.ui.Info("", "No snapshots have been taken yet.")
			return nil
		}
		for _, e := range list {
			line := string(e.Name)
			if !e.Complete {
				var have []string
				for _, m := range e.Machines {
					have = append(have, string(m.Name))
				}
				line += "  (only " + strings.Join(have, ", ") + ")"
			}
			s.ui.Say(line)
		}
		return nil
	}
	for _, m := range created {
		list, err := s.cl.ListSnapshots(s.ctx, ts.Env, m)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			s.ui.Info(m, "No snapshots have been taken yet.")
		}
		for _, sn := range list {
			if len(created) > 1 {
				s.ui.Detail(m, string(sn.Name), false)
			} else {
				s.ui.Say(string(sn.Name))
			}
		}
	}
	return nil
}

// snapPop restores the newest pushed snapshot and deletes it.
func (s *session) snapPop(ts *targetSet, sp snapOpts, perMachine bool, created []string) error {
	req, err := provisionFlags(sp.provision, nil, api.ProvisionAuto)
	if err != nil {
		return err
	}
	start := sp.start == nil || *sp.start
	del := sp.del == nil || *sp.del
	var name string
	if !perMachine {
		list, err := s.cl.ListEnvironmentSnapshots(s.ctx, ts.Env)
		if err != nil {
			return err
		}
		sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
		for _, e := range list {
			if strings.HasPrefix(string(e.Name), pushPrefix) && e.Complete {
				name = string(e.Name)
				break
			}
		}
	} else {
		var newest string
		for _, m := range created {
			list, err := s.cl.ListSnapshots(s.ctx, ts.Env, m)
			if err != nil {
				return err
			}
			sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
			var mine string
			for _, sn := range list {
				if strings.HasPrefix(string(sn.Name), pushPrefix) {
					mine = string(sn.Name)
					break
				}
			}
			if mine == "" {
				return failf("%s: no snapshot was pushed, so there is nothing to pop.", m)
			}
			if newest != "" && newest != mine {
				return failf("The machines' latest pushed snapshots differ (%s and %s); pop them one machine at a time.", newest, mine)
			}
			newest = mine
		}
		name = newest
	}
	if name == "" {
		return failf("No snapshot was pushed, so there is nothing to pop.")
	}
	if err := s.snapRestore(ts, perMachine, created, name, req.mode, start, "snapshot_pop"); err != nil {
		return err
	}
	if del {
		return s.snapDelete(ts, perMachine, created, name, "snapshot_pop")
	}
	return nil
}
