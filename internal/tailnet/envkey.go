package tailnet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
)

// An environment can have an auth key of its own: every machine of it that joins uses that key, and an environment without one
// uses the host-wide key (authkey.go). The program keeps the keys; the daemon hands a key over once.
//
// The way a key goes: the person gives it to the daemon (API or socket); the daemon checks its form and holds it in memory
// (pending, never written, logged or listed), and the program, which asks the daemon for its machines every two seconds, finds it
// at GET /env-keys/pending, keeps it in a file of mode 0600 in a directory of its own, and says so (PUT /env-keys/{env}/stored).
// Only then the daemon records that the environment has a key (tailnet.json: the name, whether it is ephemeral, when; not the key),
// forgets it, and answers the person. A program that is away, or that does not answer in time, makes the request fail with
// nothing kept. The program deletes the file of any environment that the daemon does not list as having one: that is how a
// removed key, and the key of a deleted environment, go.

// KeyDeliveryTimeout is how long a person waits for the program to keep a key.
const KeyDeliveryTimeout = 20 * time.Second

type pendingKey struct {
	id        string
	key       string
	ephemeral bool
	done      chan string // the program's answer: "" kept, else why not
}

// ErrProgramAway is returned when a key can't be handed over because the host program is not there (the web API answers 503).
var ErrProgramAway error = programAwayError{}

type programAwayError struct{}

func (programAwayError) Error() string {
	return "the host program (wei-tailscale) is not running or does not answer, and it is the one that keeps the key: start its service and try again; nothing was kept"
}
func (programAwayError) ProgramAway() bool { return true }

func (s *Service) envKeyOf(env string) *EnvKey {
	for i := range s.envKeys {
		if s.envKeys[i].Env == env {
			return &s.envKeys[i]
		}
	}
	return nil
}

func (s *Service) knowsHeld() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held != nil
}

// EnvKey says whether an environment has a key of its own. The environment must exist.
func (s *Service) EnvKey(ctx context.Context, env string) (api.TailnetEnvKey, error) {
	if _, err := s.o.Engine.GetEnvironment(ctx, env); err != nil {
		return api.TailnetEnvKey{}, err
	}
	return s.envKeyView(env), nil
}

func (s *Service) envKeyView(env string) api.TailnetEnvKey {
	s.mu.Lock()
	k := s.envKeyOf(env)
	var held bool
	if k != nil {
		held = s.held[env]
	}
	var cp EnvKey
	if k != nil {
		cp = *k
	}
	tn := ""
	for key, r := range s.reports {
		if key[0] == env && r.Tailnet != "" {
			tn = r.Tailnet
			break
		}
	}
	s.mu.Unlock()
	v := api.TailnetEnvKey{Environment: api.Name(env), Held: held, Tailnet: tn}
	if k != nil {
		t := cp.SetAt
		v.AuthKeySet, v.Ephemeral, v.SetAt = true, cp.Ephemeral, &t
	}
	return v
}

func (s *Service) envKeyViews(machines []api.TailnetMachine) []api.TailnetEnvKey {
	s.mu.Lock()
	keys := slices.Clone(s.envKeys)
	s.mu.Unlock()
	slices.SortFunc(keys, func(a, b EnvKey) int { return compare(a.Env, b.Env) })
	out := []api.TailnetEnvKey{}
	for _, k := range keys {
		v := s.envKeyView(k.Env)
		if v.Tailnet == "" {
			for _, m := range machines {
				if string(m.Environment) == k.Env && m.Tailnet != "" {
					v.Tailnet = m.Tailnet
					break
				}
			}
		}
		out = append(out, v)
	}
	return out
}

// SetEnvKey checks the form of key, hands it to the program and, when the program has kept it, records that the environment has
// one. It never gives the key back, logs it, or puts any part of it into an error.
func (s *Service) SetEnvKey(ctx context.Context, env, key string, ephemeral bool) (api.TailnetEnvKey, error) {
	if _, err := s.o.Engine.GetEnvironment(ctx, env); err != nil {
		return api.TailnetEnvKey{}, err
	}
	if !s.attempt() {
		return api.TailnetEnvKey{}, ErrAuthKeyAttempts
	}
	key = strings.TrimSpace(key)
	if len(key) > 256 || !authKeyForm.MatchString(key) {
		return api.TailnetEnvKey{}, engine.Invalid(api.FieldErrors{{Pointer: "/auth_key", Reason: badAuthKey}}, "%s", badAuthKey)
	}
	s.mu.Lock()
	conn, _ := s.connected()
	if !conn {
		s.mu.Unlock()
		return api.TailnetEnvKey{}, ErrProgramAway
	}
	if _, busy := s.pending[env]; busy {
		s.mu.Unlock()
		return api.TailnetEnvKey{}, engine.Conflict("a key for environment %q is being handed to the host program: try again in a moment", env)
	}
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	p := &pendingKey{id: hex.EncodeToString(raw[:]), key: key, ephemeral: ephemeral, done: make(chan string, 1)}
	s.pending[env] = p
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.pending[env] == p {
			delete(s.pending, env)
		}
		p.key = "" // not kept in memory a moment longer than it is needed
		s.mu.Unlock()
	}()

	select {
	case problem := <-p.done:
		if problem != "" {
			// What the program says is its own words, cleaned; the key is cut out in case it echoed it.
			return api.TailnetEnvKey{}, engine.Unavailable("the host program could not keep the key: %s", strings.ReplaceAll(problem, key, "[the key]"))
		}
	case <-time.After(KeyDeliveryTimeout):
		return api.TailnetEnvKey{}, ErrProgramAway
	case <-ctx.Done():
		return api.TailnetEnvKey{}, ctx.Err()
	}
	s.mu.Lock()
	next := slices.Clone(s.envKeys)
	rec := EnvKey{Env: env, Ephemeral: ephemeral, SetAt: s.o.Now().UTC().Truncate(time.Second)}
	if i := slices.IndexFunc(next, func(k EnvKey) bool { return k.Env == env }); i >= 0 {
		next[i] = rec
	} else {
		next = append(next, rec)
	}
	if err := s.persist(s.list, next, s.defaults); err != nil {
		s.mu.Unlock()
		return api.TailnetEnvKey{}, fmt.Errorf("the key was kept by the host program, but the daemon could not record it: %w", pathless(err))
	}
	s.envKeys = next
	if s.held == nil {
		s.held = map[string]bool{}
	}
	s.held[env] = true
	s.mu.Unlock()
	s.o.Log.Info("environment got an auth key of its own", "environment", env, "ephemeral", ephemeral) // never with the key
	s.notify()
	return s.envKeyView(env), nil
}

// ClearEnvKey takes an environment's own key away; the program deletes its copy at its next question. Not having one is not an
// error. The environment need not exist (a key outlives a mistake, not an environment: see ForgetEnvironment).
func (s *Service) ClearEnvKey(ctx context.Context, env string) (api.TailnetEnvKey, error) {
	if err := s.forget(env); err != nil {
		return api.TailnetEnvKey{}, err
	}
	return api.TailnetEnvKey{Environment: api.Name(env)}, nil
}

func (s *Service) forget(env string) error {
	s.mu.Lock()
	i := slices.IndexFunc(s.envKeys, func(k EnvKey) bool { return k.Env == env })
	if i < 0 {
		s.mu.Unlock()
		return nil
	}
	next := slices.Delete(slices.Clone(s.envKeys), i, i+1)
	if err := s.persist(s.list, next, s.defaults); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("the key could not be taken away: %w", pathless(err))
	}
	s.envKeys = next
	delete(s.held, env)
	s.mu.Unlock()
	s.o.Log.Info("environment's own auth key taken away", "environment", env)
	s.notify()
	return nil
}

// ForgetEnvironment is told that an environment was deleted: its key goes with it.
func (s *Service) ForgetEnvironment(env string) {
	if err := s.forget(env); err != nil {
		s.o.Log.Warn("the key of a deleted environment could not be taken away", "environment", env, "error", err.Error())
	}
}

// PendingKeys implements narrow.KeyHooks.
func (s *Service) PendingKeys() []narrow.PendingKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []narrow.PendingKey
	for env, p := range s.pending {
		if p.key != "" {
			out = append(out, narrow.PendingKey{Env: env, ID: p.id, Key: p.key, Ephemeral: p.ephemeral})
		}
	}
	return out
}

// KeyStored implements narrow.KeyHooks.
func (s *Service) KeyStored(env, id, problem string) {
	s.mu.Lock()
	p := s.pending[env]
	if p == nil || p.id != id {
		s.mu.Unlock()
		return // an answer for a key that is no longer waiting
	}
	// The program has answered: the key is not handed out again while SetEnvKey wakes up and takes the entry away (a program
	// that asks once more in that moment would be given it a second time), and it leaves memory a moment sooner.
	p.key = ""
	s.mu.Unlock()
	select {
	case p.done <- problem:
	default:
	}
}

// Watch forgets the key of an environment that is deleted, following the engine's state until ctx ends.
func (s *Service) Watch(ctx context.Context, eng engine.Engine) {
	for ctx.Err() == nil {
		if st, err := eng.WatchState(ctx); err == nil {
			for {
				ev, err := st.Next(ctx)
				if err != nil {
					break
				}
				if ev.Kind == api.StateKindEnvironmentRemoved {
					s.ForgetEnvironment(string(ev.Name))
				}
			}
			st.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
