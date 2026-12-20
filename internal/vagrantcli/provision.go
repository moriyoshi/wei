package vagrantcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/api"
)

// provRequest says which provisioners to run: the daemon's modes plus the
// names or types of --provision-with.
type provRequest struct {
	mode api.ProvisionMode
	only []string
}

// wants applies the daemon's rules to one provisioner (see ProvisionMode in
// the API): `only` runs what it names even when marked never; `never` runs
// nothing; otherwise `always` ones run, and `once` ones run when they haven't
// succeeded, or on every call with mode `always`.
func (r provRequest) wants(p provInfo, last api.ProvStatus) bool {
	if len(r.only) > 0 {
		return slices.Contains(r.only, p.Name) || slices.Contains(r.only, p.Type)
	}
	if r.mode == api.ProvisionNever {
		return false
	}
	switch p.Run {
	case api.RunNever:
		return false
	case api.RunAlways:
		return true
	}
	return r.mode == api.ProvisionAlways || last != api.ProvSucceeded
}

// needsSegments says whether provisioning of these machines can't be left to
// the daemon in one call: a provisioner that runs on the host sits between
// the daemon's.
func needsSegments(m *mapped, names []string) bool {
	if m == nil {
		return false
	}
	for _, n := range names {
		if p := m.plan(n); p != nil && p.hasHost() {
			return true
		}
	}
	return false
}

// hostRecord remembers which provisioners the CLI ran for a machine, since
// the daemon knows nothing about them. It is tied to the machine instance:
// a machine that is made again starts over, as with `run: once`.
type hostRecord struct {
	Created string          `json:"created"`
	Done    map[string]bool `json:"done"`
}

func (s *session) hostRecordPath(ts *targetSet, machine string) (string, error) {
	dir, err := s.sshState(ts, machine)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "host-provisioners.json"), nil
}

func (s *session) readHostRecord(ts *targetSet, machine, created string) hostRecord {
	p, err := s.hostRecordPath(ts, machine)
	if err != nil {
		return hostRecord{Done: map[string]bool{}}
	}
	var r hostRecord
	if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &r) == nil && r.Created == created && r.Done != nil {
		return r
	}
	return hostRecord{Created: created, Done: map[string]bool{}}
}

func (s *session) writeHostRecord(ts *targetSet, machine string, r hostRecord) {
	p, err := s.hostRecordPath(ts, machine)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	data, _ := json.Marshal(r)
	_ = writeFileAtomic(p, data, 0o600)
}

func createdKey(m api.Machine) string {
	if m.CreatedAt == nil {
		return ""
	}
	return m.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// provisionSegments provisions machines whose provisioners include some that
// run on the host. For each machine, in parallel if asked, it goes through the
// provisioners in the Vagrantfile's order: a run of the daemon's provisioners
// is one `:provision` call naming exactly those that should run (so `run:
// once` holds, as the daemon is told what to run rather than asked to
// decide), and a provisioner of the host runs here.
func (s *session) provisionSegments(ctx context.Context, ts *targetSet, m *mapped, names []string, req provRequest, parallel bool) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	run := func(name string) {
		defer wg.Done()
		if err := s.provisionMachine(ctx, ts, m, m.plan(name), req); err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}
	}
	for _, n := range names {
		wg.Add(1)
		if parallel {
			go run(n)
		} else {
			run(n)
		}
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (s *session) provisionMachine(ctx context.Context, ts *targetSet, m *mapped, plan *machinePlan, req provRequest) error {
	name := plan.Name
	cur, err := s.cl.GetMachine(ctx, ts.Env, name)
	if err != nil {
		return err
	}
	if cur.State != api.StateRunning {
		return failf("%s: the machine isn't running, so it can't be provisioned.", name)
	}
	rec := s.readHostRecord(ts, name, createdKey(cur))
	rend := newRenderer(s.ui, m.KeepColor)
	for _, seg := range plan.Segs {
		if seg.Host != nil {
			p := *seg.Host
			last := api.ProvPending
			if rec.Done[p.Name] {
				last = api.ProvSucceeded
			}
			if !req.wants(p, last) {
				continue
			}
			s.ui.Info(name, fmt.Sprintf("Running provisioner: %s (ansible, on the host)...", p.Name))
			if err := s.runHostAnsible(ctx, ts, plan, &p); err != nil {
				return fmt.Errorf("%s: the provisioner %q failed: %w", name, p.Name, err)
			}
			rec.Done[p.Name] = true
			s.writeHostRecord(ts, name, rec)
			continue
		}
		// The daemon's statuses are read again for each run: an earlier
		// segment (or an earlier call) may have changed them.
		cur, err = s.cl.GetMachine(ctx, ts.Env, name)
		if err != nil {
			return err
		}
		status := map[string]api.ProvStatus{}
		for _, pi := range cur.Provisioners {
			status[string(pi.Name)] = pi.Status
		}
		var only []string
		for _, p := range seg.Daemon {
			if req.wants(p, status[p.Name]) {
				only = append(only, p.Name)
			}
		}
		if len(only) == 0 {
			continue
		}
		_, err := s.runOp(func() (*clientOp, error) {
			return s.cl.Provision(ctx, ts.Env, &api.ProvisionRequest{Machines: []api.Name{api.Name(name)}, Only: only, Parallel: false})
		}, rend)
		if err != nil {
			return err
		}
	}
	return nil
}

// joinNames formats names for a message.
func joinNames(names []string) string { return strings.Join(names, ", ") }
