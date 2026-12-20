package incusengine

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"

	iapi "github.com/lxc/incus/v7/shared/api"
	"golang.org/x/crypto/ssh"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

func keysDir(stateRoot string) string { return filepath.Join(stateRoot, "keys") }

func (e *Engine) keyPath(instance string) string {
	return filepath.Join(keysDir(e.o.Store.Root()), instance, "id_ed25519")
}

// ensureKey returns the machine's SSH public key, creating the key pair on
// first use. The private key stays in the state directory with mode 0600; it
// is handed out only by ssh-config.
func (e *Engine) ensureKey(instance string) (string, error) {
	e.keyMu.Lock()
	defer e.keyMu.Unlock()
	path := e.keyPath(instance)
	if b, err := os.ReadFile(path + ".pub"); err == nil {
		if _, err := os.Stat(path); err == nil {
			return string(trimNL(b)), nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "wei "+instance)
	if err != nil {
		return "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", err
	}
	line := string(trimNL(ssh.MarshalAuthorizedKey(sp)))
	// Public key first: its presence alone must never make a half-written
	// private key look complete, so the check above needs both files.
	if err := writeFile(path+".pub", []byte(line+"\n"), 0o644); err != nil {
		return "", err
	}
	if err := writeFile(path, pem.EncodeToMemory(blk), 0o600); err != nil {
		return "", err
	}
	return line, nil
}

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

// writeFile writes atomically with the given mode.
func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".key-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (e *Engine) removeKey(instance string) {
	_ = os.RemoveAll(filepath.Dir(e.keyPath(instance)))
}

// sshReady returns the machine's instance and SSH record when it runs with an SSH server that is forwarded; Conflict otherwise.
func (e *Engine) sshReady(env, name string) (*iapi.InstanceFull, machine.SSHRecord, error) {
	var rec machine.SSHRecord
	m, err := e.machineRef(env, name)
	if err != nil {
		return nil, rec, err
	}
	if m.State != api.StateRunning {
		return nil, rec, engine.Conflict("machine %q is not running", name)
	}
	inst := e.instanceFor(env, name)
	if inst == nil || !machine.Decode(inst.Config, machine.KeySSH, &rec) || rec.HostPort == 0 {
		return nil, rec, engine.Conflict("machine %q has not finished its setup; run `up` again", name)
	}
	if !rec.Server {
		return nil, rec, engine.Conflict("machine %q has no SSH server: %s", name, e.sshWhy(inst, rec))
	}
	return inst, rec, nil
}

// GetSSHConfig implements engine.Engine. It reads no key: the key has its own answer (GetSSHKey).
func (e *Engine) GetSSHConfig(ctx context.Context, env, name string) (api.SSHConfig, error) {
	inst, rec, err := e.sshReady(env, name)
	if err != nil {
		return api.SSHConfig{}, err
	}
	user := api.DefaultSSHUser
	var g machine.GuestRecord
	if machine.Decode(inst.Config, machine.KeyGuest, &g) && g.Name != "" {
		user = g.Name
	}
	spec, _ := e.machineSpecOf(env, name)
	hostKeys := rec.HostKeys
	if hostKeys == nil {
		hostKeys = []string{}
	}
	return api.SSHConfig{Host: sshListenIP, Port: rec.HostPort, User: user,
		HostKeys: hostKeys, ForwardAgent: spec.SSH.ForwardAgent}, nil
}

// GetSSHKey implements engine.Engine.
func (e *Engine) GetSSHKey(ctx context.Context, env, name string) (api.SSHKey, error) {
	inst, _, err := e.sshReady(env, name)
	if err != nil {
		return api.SSHKey{}, err
	}
	key, err := os.ReadFile(e.keyPath(inst.Name))
	if err != nil {
		return api.SSHKey{}, engine.Conflict("the SSH key of machine %q is missing; run `reload` to create a new one", name)
	}
	return api.SSHKey{PrivateKey: string(key)}, nil
}

// machineSpecOf returns a machine's spec from its environment.
func (e *Engine) machineSpecOf(env, name string) (api.MachineSpec, bool) {
	s, err := e.o.Store.GetSpec(env)
	if err != nil {
		return api.MachineSpec{}, false
	}
	for _, m := range s.Spec.Machines {
		if string(m.Name) == name {
			return m, true
		}
	}
	return api.MachineSpec{}, false
}

var _ = fmt.Sprintf
