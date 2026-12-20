// Package imbhstore is the logstore.Store made on IMBH (an embedded database for logs, metrics and
// traces, written in Rust), called through bao: the library is linked into this Go program as .syso files,
// no cgo. It is meant to run in a program of its own (cmd/wei-logd), reached through
// package remote.
//
// IMBH keeps records and answers queries; it has no delete of a record and no share for a machine, and
// it works on its own clock. What the Store needs beyond that is here:
//
//   - A database (a directory) for each machine. Deleting a machine closes it and removes the directory.
//   - IDs: the store counts them (global, in the order of appending), reserving ranges in a file, so that
//     they ascend over restarts.
//   - A checkpoint is a row of its own in the same request as the records, so both are stored or neither.
//   - Retention: records are never removed one by one. A "floor" (an ID, kept in a file) hides the records
//     under it; age and size move it. The counters (records, bytes, oldest) are kept in memory, and in a
//     file when a database is closed (counted again after a crash). The disk is freed when IMBH drops a
//     whole segment (by age, in days; and by its own size limit), later than the floor moves. Usage and
//     the limits count what the floor leaves.
//   - Many machines, little memory: a database is opened when it is used and closed when it is not (the
//     least recently used goes first), so that a few are open whatever the number of machines.
//   - A machine whose directory or database is damaged is set aside (moved to quarantine/, never deleted)
//     and reported by Problems; the others go on.
package imbhstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

// Options of the store on disk.
type Options struct {
	logstore.Options
	// Dir holds the databases (mode 0700, the program's own).
	Dir string
	// MemoryBudgetBytes is the memory that all open databases together may use for their buffers and caches
	// (0: 256 MiB). Each open database gets its share, MemoryBudgetBytes / MaxOpen, at least 8 MiB.
	MemoryBudgetBytes uint64
	// MaxOpen is how many machines' databases are open at once (0: 1024). Others are opened when used; the
	// least recently used one is closed (sealing its buffer) to make room.
	MaxOpen int
	// IdleClose closes a database that was not used for this long (0: 10 minutes). Closing seals the buffer
	// into a segment, so a very short time makes many small segments.
	IdleClose time.Duration
	// WAL is IMBH's write-ahead-log mode: "always" (the default here: an acknowledged append is on disk, the
	// log is fsynced before the answer), "interval=<seconds>" or "off".
	WAL string
	// A buffer becomes a segment on disk (and IMBH applies its retention) when it holds SealBufferBytes (0: 8 MiB),
	// when the log of the database has SealWALBytes (0: 16 MiB), or when SealEvery has passed since the last time
	// and there is something in it (0: 1 hour). SealEvery is also how long a record can live only in the log, and
	// (with the retention in days) how long a record can stay on disk after its time is up. The checks are made
	// every JanitorEvery (0: 10 seconds). The program does this itself and IMBH's own scheduler is not used: it
	// holds a close for up to a second, and a database per machine is closed often.
	//
	// A batch costs IMBH's memory far more than its bytes: an append of one line holds some 60 KiB until it is sealed
	// (arrow's builders reserve room for 1024 rows of every column; measured). So the program counts batches too:
	// a database seals at SealBatches appended since the last seal (0: 1024), and all together at most
	// BatchBudget batches (0: MemoryBudgetBytes / 4 / 64 KiB) wait; the one with the most is sealed first.
	SealBatches int
	// QueryBudget is how long a search may read before it hands back what it has (0: 5 seconds, see Query).
	QueryBudget     time.Duration
	BatchBudget     int
	SealBufferBytes int64
	SealWALBytes    int64
	SealEvery       time.Duration
	JanitorEvery    time.Duration
	// OnProblem is told of every Problem when it is found (nil: nothing).
	OnProblem func(Problem)
}

// Problem is something found damaged. It was set aside, not deleted: Where says where it is.
type Problem struct {
	At      time.Time `json:"at"`
	Machine string    `json:"machine,omitempty"`
	What    string    `json:"what"`
	Where   string    `json:"where,omitempty"`
}

// layoutVersion is the version of what this package writes in its directory (the file "version").
const layoutVersion = 1

// batchCost is what a batch of few rows takes in IMBH's memory while it waits to be sealed.
const batchCost = 64 << 10

const batchCostKiB = batchCost >> 10

// ErrNewerLayout is what Open says of a directory that a newer version wrote.
var ErrNewerLayout = errors.New("the log store was written by a newer version of the program: update the program, or move the directory away")

type mach struct {
	key     logstore.Key
	dir     string
	eng     *engine       // nil while the database is closed
	closing chan struct{} // not nil while a database that was let go is still being closed (IMBH takes up to a second)
	users   int           // calls that use eng; it is not closed meanwhile
	wmu     sync.Mutex    // one writer at a time
	last    time.Time
	sealed  time.Time // when the buffer was last made a segment
	pending int       // what the batches appended since then hold in memory, in KiB (see batchCostKiB)
	floor   string    // records with an id up to this are gone
	records int64
	bytes   int64
	oldest  time.Time
	newest  time.Time
	maxID   uint64
	// disorder: a record came with a time before an earlier one's (the clock went back), so ids and times are not in
	// the same order and a search cannot be cut by time. Cleared when the machine is empty.
	disorder bool
	cp       *logstore.Checkpoint
}

// state is what a machine's counters are on disk (state.json), written when its database is closed. It is
// marked dirty while the database is open, and after a crash the records are counted again.
type state struct {
	V       int                  `json:"v"`
	Dirty   bool                 `json:"dirty"`
	Records int64                `json:"records"`
	Bytes   int64                `json:"bytes"`
	Oldest  time.Time            `json:"oldest"`
	Newest  time.Time            `json:"newest"`
	MaxID   uint64               `json:"max_id"`
	CP      *logstore.Checkpoint `json:"cp,omitempty"`
	// Disorder: see mach.disorder
	Disorder bool `json:"disorder,omitempty"`
}

// Store is a logstore.Store on IMBH.
type Store struct {
	o    Options
	mu   sync.Mutex
	done bool
	m    map[logstore.Key]*mach

	seq, ceil uint64
	total     int64 // bytes of all machines
	records   int64
	open      int // machines with an open database
	pendTotal int // the same for all machines
	sealing   bool
	trimming  bool
	ingest    chan struct{} // at most 16 appends write at the same time: each takes a thread while the database syncs
	problems  []Problem
	stop      chan struct{}
	wg        sync.WaitGroup
}

const (
	idBlock   = 1 << 16
	trimBatch = 1000
)

var _ logstore.Store = (*Store)(nil)

// Open opens the store in o.Dir.
func Open(o Options) (*Store, error) {
	o.Options = o.Options.WithDefaults()
	if o.MaxOpen <= 0 {
		o.MaxOpen = 1024
	}
	if o.IdleClose <= 0 {
		o.IdleClose = 10 * time.Minute
	}
	if o.WAL == "" {
		o.WAL = "always"
	}
	if o.QueryBudget <= 0 {
		o.QueryBudget = 5 * time.Second
	}
	if o.SealBatches <= 0 {
		o.SealBatches = 256
	}
	if o.SealBufferBytes <= 0 {
		o.SealBufferBytes = 8 << 20
	}
	if o.SealWALBytes <= 0 {
		o.SealWALBytes = 16 << 20
	}
	if o.SealEvery <= 0 {
		o.SealEvery = time.Hour
	}
	if o.JanitorEvery <= 0 {
		o.JanitorEvery = 10 * time.Second
	}
	if o.MemoryBudgetBytes == 0 {
		o.MemoryBudgetBytes = 256 << 20
	}
	if o.BatchBudget <= 0 {
		o.BatchBudget = int(o.MemoryBudgetBytes / 4 / batchCost)
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{o: o, m: map[logstore.Key]*mach{}, stop: make(chan struct{}), ingest: make(chan struct{}, 16)}
	if err := s.checkVersion(); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(filepath.Join(o.Dir, "trash")) // what a delete that was cut short left
	if b, err := os.ReadFile(filepath.Join(o.Dir, "seq")); err == nil {
		n, perr := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		if perr != nil {
			s.setAside(filepath.Join(o.Dir, "seq"), "", "the file of id ranges is damaged; ids go on after the highest one found")
			s.ceil = idBlock // the highest id found below decides
		} else {
			s.ceil = n
		}
		s.seq = s.ceil
	}
	ents, err := os.ReadDir(o.Dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "m-") {
			continue
		}
		s.loadMachine(filepath.Join(o.Dir, e.Name()))
	}
	s.seq = max(s.seq, s.ceil)
	for _, m := range s.m {
		s.seq = max(s.seq, m.maxID)
	}
	if s.seq >= s.ceil { // the file was lost or behind: start a new range above everything
		s.ceil = s.seq
	}
	s.wg.Add(1)
	go s.janitor()
	return s, nil
}

func (s *Store) checkVersion() error {
	path := filepath.Join(s.o.Dir, "version")
	b, err := os.ReadFile(path)
	if err == nil {
		var v int
		if _, serr := fmt.Sscanf(string(b), "imbhstore-layout %d", &v); serr != nil {
			s.setAside(path, "", "the version file is damaged; the layout is taken to be "+strconv.Itoa(layoutVersion))
		} else if v > layoutVersion {
			return fmt.Errorf("%w (layout %d, this program knows %d)", ErrNewerLayout, v, layoutVersion)
		} else if v == layoutVersion {
			return nil
		}
	}
	return writeFile(path, []byte(fmt.Sprintf("imbhstore-layout %d\n", layoutVersion)))
}

func (s *Store) problem(machine, what, where string) {
	p := Problem{At: time.Now().UTC(), Machine: machine, What: what, Where: where}
	s.problems = append(s.problems, p)
	if len(s.problems) > 1000 {
		s.problems = s.problems[1:]
	}
	if s.o.OnProblem != nil {
		s.o.OnProblem(p)
	}
}

// setAside moves a file or directory to quarantine/ (never deletes it) and reports it.
func (s *Store) setAside(path, machine, what string) {
	qdir := filepath.Join(s.o.Dir, "quarantine")
	_ = os.MkdirAll(qdir, 0o700)
	dst := filepath.Join(qdir, fmt.Sprintf("%s-%d", filepath.Base(path), time.Now().UnixNano()))
	if err := os.Rename(path, dst); err != nil {
		s.problem(machine, what+" (and it could not be moved away: "+err.Error()+")", path)
		return
	}
	syncDir(filepath.Dir(path))
	syncDir(qdir)
	s.problem(machine, what, dst)
}

func dirName(k logstore.Key) string {
	h := sha256.Sum256([]byte(k.Env + "\x00" + k.Machine))
	return "m-" + hex.EncodeToString(h[:16])
}

func (s *Store) retentionDays() uint64 {
	d := uint64((s.o.Retention + 24*time.Hour - 1) / (24 * time.Hour))
	return max(d, 1)
}

func (s *Store) engineOptions(dir string) EngineOptions {
	budget := max(s.o.MemoryBudgetBytes/uint64(s.o.MaxOpen), 8<<20)
	return EngineOptions{Path: filepath.Join(dir, "db"), RetentionDays: s.retentionDays(), MaxDiskBytes: uint64(s.o.MaxBytes),
		MemoryBudgetBytes: budget, WorkerThreads: 4, Wal: s.o.WAL}
}

func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// loadMachine reads a machine's directory at start. A directory that cannot be read is set aside.
func (s *Store) loadMachine(dir string) {
	b, err := os.ReadFile(filepath.Join(dir, "key.json"))
	var k logstore.Key
	if err != nil || json.Unmarshal(b, &k) != nil || k.Machine == "" {
		if err != nil && os.IsNotExist(err) {
			if _, serr := os.Stat(filepath.Join(dir, "db")); serr != nil {
				_ = os.RemoveAll(dir) // made and cut short before anything was in it
				return
			}
		}
		s.setAside(dir, "", "the key of a machine's directory is missing or damaged: its records are not served")
		return
	}
	m := &mach{key: k, dir: dir}
	name := k.Env + "/" + k.Machine
	if fb, err := os.ReadFile(filepath.Join(dir, "floor")); err == nil {
		if f := strings.TrimSpace(string(fb)); isID(f) {
			m.floor = f
		} else {
			s.setAside(dir, name, "the floor of the machine's retention is damaged: the machine is set aside, a new one starts")
			return
		}
	}
	var st state
	if sb, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil && json.Unmarshal(sb, &st) == nil && st.V == 1 && !st.Dirty {
		m.records, m.bytes, m.oldest, m.newest, m.maxID = st.Records, st.Bytes, st.Oldest, st.Newest, st.MaxID
		m.cp, m.disorder = st.CP, st.Disorder
	} else {
		// no state, a damaged one, or the process died with the database open: count again
		if err := s.ensureOpen(m); err != nil {
			s.setAside(dir, name, "the database cannot be opened ("+err.Error()+")")
			return
		}
		if err := s.recount(context.Background(), m); err != nil {
			_ = s.closeEngine(m)
			s.setAside(dir, name, "the database cannot be read ("+err.Error()+")")
			return
		}
		_ = s.closeEngine(m)
	}
	s.m[k] = m
	s.total += m.bytes
	s.records += m.records
}

// ensureOpen opens the machine's database (s.mu held, or before the store is shared).
func (s *Store) ensureOpen(m *mach) error {
	m.last = time.Now()
	if m.eng != nil {
		return nil
	}
	s.waitClosed(m)
	for s.open >= s.o.MaxOpen {
		var lru *mach
		for _, o := range s.m {
			if o.eng != nil && o.users == 0 && (lru == nil || o.last.Before(lru.last)) {
				lru = o
			}
		}
		if lru == nil {
			break // all are in use: go over for the moment
		}
		s.evict(lru)
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(m.dir, "key.json")); err != nil {
		kb, _ := json.Marshal(m.key)
		if err := writeFile(filepath.Join(m.dir, "key.json"), kb); err != nil {
			return err
		}
	}
	if err := s.saveState(m, true); err != nil { // dirty while open
		return err
	}
	keepSegments(m.dir)
	eng, err := openEngine(s.engineOptions(m.dir))
	if err != nil {
		// IMBH 0.10 refuses a damaged MANIFEST before it touches a file ("corrupt manifest ..."): the machine is set
		// aside like one found damaged by the check below (0.9 opened it as an empty database).
		if isDamage(err) {
			why := "the database cannot be opened, it is damaged: " + err.Error()
			s.dropDamaged(m, why)
			return errors.New("the machine's database was damaged and has been set aside (" + why + ")")
		}
		return err
	}
	// IMBH before 0.10 opened a database whose MANIFEST is damaged as an empty one, without a word (measured), and a
	// torn state can still look empty. The store knows the id of the last row it wrote: a database that does not
	// hold it is not what the store wrote. (This reads the newest segment only; counting all the rows took a second
	// for 5 million.)
	if m.records > 0 && m.maxID > 0 {
		rows, _, cerr := eng.rows(context.Background(), `SELECT count(*) AS n FROM logs WHERE CAST(observed_time AS BIGINT) >= `+strconv.FormatUint(m.maxID, 10), 1)
		var n int64
		if cerr == nil && len(rows) == 1 {
			_ = json.Unmarshal(rows[0]["n"], &n)
		}
		if cerr != nil || n < 1 {
			_ = eng.close()
			why := fmt.Sprintf("the database does not hold the last row the store wrote (id %s): it is damaged", idOf(m.maxID))
			if cerr != nil {
				why = "the database cannot be read: " + cerr.Error()
			}
			s.dropDamaged(m, why)
			return errors.New("the machine's database was damaged and has been set aside (" + why + ")")
		}
	}
	_ = os.RemoveAll(filepath.Join(m.dir, "keep")) // the database is what the store wrote: the links are not needed
	m.eng = eng
	s.open++
	m.pending = 0
	// what the log of a crashed run gave back is in memory now, as one batch per append: make a segment of it
	if out, err := eng.call(context.Background(), opStats, nil); err == nil {
		var st struct {
			B int64 `json:"buffer_bytes"`
		}
		if json.Unmarshal(out, &st) == nil && st.B > 0 {
			_, _ = eng.call(context.Background(), opMaintain, nil)
		}
	}
	m.sealed = time.Now()
	return nil
}

// keepSegments makes a second name (a hard link, no copy) for every segment file of the machine in keep/ before
// IMBH opens the database. IMBH deletes the segment files that its MANIFEST does not name, and a damaged MANIFEST
// names none (measured): without these links, setting a machine aside after such an open would set aside a
// directory with no data in it. They are removed when the database has been checked.
func keepSegments(dir string) {
	keep := filepath.Join(dir, "keep")
	_ = os.RemoveAll(keep)
	_ = filepath.WalkDir(filepath.Join(dir, "db"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".parquet") {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		dst := filepath.Join(keep, strings.ReplaceAll(rel, string(filepath.Separator), "_"))
		if os.MkdirAll(keep, 0o700) == nil {
			_ = os.Link(p, dst)
		}
		return nil
	})
}

// dropDamaged sets the machine's directory aside (never deletes it), forgets the machine (its next append starts a
// new database) and reports it. s.mu is held.
func (s *Store) dropDamaged(m *mach, why string) {
	name := m.key.Env + "/" + m.key.Machine
	s.total -= m.bytes
	s.records -= m.records
	delete(s.m, m.key)
	s.setAside(m.dir, name, why)
}

func (s *Store) stateOf(m *mach, dirty bool) []byte {
	b, _ := json.Marshal(state{V: 1, Dirty: dirty, Records: m.records, Bytes: m.bytes, Oldest: m.oldest, Newest: m.newest, MaxID: m.maxID, CP: m.cp, Disorder: m.disorder})
	return b
}

func (s *Store) saveState(m *mach, dirty bool) error {
	return writeFile(filepath.Join(m.dir, "state.json"), s.stateOf(m, dirty))
}

// waitClosed waits until a database that was let go (evict) is closed: the same directory is not opened twice.
func (s *Store) waitClosed(m *mach) {
	if ch := m.closing; ch != nil {
		<-ch
		m.closing = nil
	}
}

// closeEngine seals and closes the machine's database and saves its counters as clean. IMBH needs up to a second
// to close (its maintenance loop looks at the clock once a second), so the paths that run often use evict.
func (s *Store) closeEngine(m *mach) error {
	s.waitClosed(m)
	if m.eng == nil {
		return nil
	}
	err := m.eng.close()
	m.eng = nil
	s.open--
	s.pendTotal -= m.pending
	m.pending = 0
	if err != nil {
		return err // the state stays dirty: a restart counts again
	}
	return s.saveState(m, false)
}

// evict lets go of the machine's database at once (the lock is not held for the second the close takes): the
// close runs on its own, and opening the same machine again waits for it. The counters cannot change meanwhile,
// since every use of the machine goes through ensureOpen.
func (s *Store) evict(m *mach) {
	if m.eng == nil {
		return
	}
	eng, st := m.eng, s.stateOf(m, false)
	name := m.key.Env + "/" + m.key.Machine
	dir := m.dir
	ch := make(chan struct{})
	m.eng, m.closing = nil, ch
	s.open--
	s.pendTotal -= m.pending
	m.pending = 0
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		err := eng.close()
		if err == nil {
			err = writeFile(filepath.Join(dir, "state.json"), st) // clean only when the close worked
		}
		close(ch)
		if err != nil {
			s.mu.Lock()
			s.problem(name, "closing the database: "+err.Error(), "")
			s.mu.Unlock()
		}
	}()
}

// recount counts the records over the floor, the highest id, and the last checkpoint.
func (s *Store) recount(ctx context.Context, m *mach) error {
	rows, _, err := m.eng.rows(ctx, `SELECT count(*) AS n, coalesce(sum(CAST(json_get_str(attributes,'size') AS BIGINT)),0) AS b, min(time) AS o, max(time) AS w FROM logs WHERE json_get_str(attributes,'row')='r' AND json_get_str(attributes,'id') > `+lit(m.floor), 1)
	if err != nil {
		return err
	}
	m.records, m.bytes, m.oldest, m.newest = 0, 0, time.Time{}, time.Time{}
	if len(rows) == 1 {
		_ = json.Unmarshal(rows[0]["n"], &m.records)
		_ = json.Unmarshal(rows[0]["b"], &m.bytes)
		if m.records > 0 {
			m.oldest, m.newest = parseTime(rows[0]["o"]), parseTime(rows[0]["w"])
			m.disorder = true // not known: searches then read all of the machine's time, as slow as they are right
		}
	}
	if m.maxID == 0 || m.cp == nil {
		rows, _, err = m.eng.rows(ctx, `SELECT max(json_get_str(attributes,'id')) AS id FROM logs`, 1)
		if err != nil {
			return err
		}
		if len(rows) == 1 {
			var id string
			if json.Unmarshal(rows[0]["id"], &id) == nil && isID(id) {
				m.maxID, _ = strconv.ParseUint(id, 16, 64)
			}
		}
		rows, _, err = m.eng.rows(ctx, `SELECT json_get_str(attributes,'cp') AS cp FROM logs WHERE json_get_str(attributes,'row')='c' ORDER BY json_get_str(attributes,'id') DESC LIMIT 1`, 1)
		if err != nil {
			return err
		}
		if len(rows) == 1 {
			var raw string
			var cp logstore.Checkpoint
			if json.Unmarshal(rows[0]["cp"], &raw) == nil && json.Unmarshal([]byte(raw), &cp) == nil {
				m.cp = &cp
			}
		}
	}
	return nil
}

// janitor closes databases that are idle, makes segments of buffers by the rules of Options, and keeps the disk
// use and the age of the records under their limits.
func (s *Store) janitor() {
	defer s.wg.Done()
	t := time.NewTicker(s.o.JanitorEvery)
	defer t.Stop()
	lastDisk := time.Now()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		ctx := context.Background()
		if err := s.enforce(ctx); err != nil {
			s.mu.Lock()
			s.problem("", "keeping to the retention: "+err.Error(), "")
			s.mu.Unlock()
		}
		s.mu.Lock()
		if s.done {
			s.mu.Unlock()
			return
		}
		if time.Since(lastDisk) >= 6*s.o.JanitorEvery {
			lastDisk = time.Now()
			if err := s.enforceDisk(ctx); err != nil {
				s.problem("", "keeping the disk use under the limit: "+err.Error(), "")
			}
		}
		type job struct {
			m   *mach
			eng *engine
		}
		var due []job
		for _, m := range s.m {
			if m.eng == nil {
				continue
			}
			if m.users == 0 && time.Since(m.last) > s.o.IdleClose {
				s.evict(m) // the close seals
				continue
			}
			if m.sealed.IsZero() {
				m.sealed = time.Now()
			}
			m.users++ // not closed meanwhile
			due = append(due, job{m, m.eng})
		}
		s.mu.Unlock()
		for _, j := range due {
			s.sealIfDue(ctx, j.m, j.eng)
		}
	}
}

// sealIfTooMany starts the sealing of what waits in memory when it is too much (s.mu held; it only starts it).
func (s *Store) sealIfTooMany(m *mach) {
	if s.sealing || s.done {
		return
	}
	if m.pending < s.o.SealBatches*batchCostKiB && s.pendTotal < s.o.BatchBudget*batchCostKiB {
		return
	}
	s.sealing = true
	s.wg.Add(1)
	go s.sealWorker()
}

// sealWorker seals the databases that hold the most batches, one at a time and outside the lock, until what waits is
// under the limits.
func (s *Store) sealWorker() {
	defer s.wg.Done()
	for {
		s.mu.Lock()
		var big *mach
		for _, m := range s.m {
			if m.eng != nil && m.pending > 0 && (big == nil || m.pending > big.pending) {
				big = m
			}
		}
		if s.done || big == nil || (big.pending < s.o.SealBatches*batchCostKiB && s.pendTotal <= s.o.BatchBudget*batchCostKiB/2) {
			s.sealing = false
			s.mu.Unlock()
			return
		}
		big.users++
		n := big.pending
		eng := big.eng
		s.mu.Unlock()
		_, err := eng.call(context.Background(), opMaintain, nil)
		s.mu.Lock()
		big.users--
		if err != nil {
			s.problem(big.key.Env+"/"+big.key.Machine, "sealing the buffer: "+err.Error(), "")
			s.sealing = false
			s.mu.Unlock()
			return
		}
		big.pending -= min(n, big.pending)
		s.pendTotal -= min(n, s.pendTotal)
		big.sealed = time.Now()
		s.mu.Unlock()
	}
}

// sealIfDue asks the database how much it holds in memory and in its log, and makes a segment of it if the rules
// say so (it holds the machine's users count, which the caller took).
func (s *Store) sealIfDue(ctx context.Context, m *mach, eng *engine) {
	var st struct{ BufferBytes, WalBytes int64 }
	var err error
	defer func() {
		s.mu.Lock()
		m.users--
		if err != nil {
			s.problem(m.key.Env+"/"+m.key.Machine, "sealing the buffer: "+err.Error(), "")
		}
		s.mu.Unlock()
	}()
	var out []byte
	if out, err = eng.call(ctx, opStats, nil); err != nil {
		return
	}
	if err = json.Unmarshal(out, &struct {
		B *int64 `json:"buffer_bytes"`
		W *int64 `json:"wal_bytes"`
	}{&st.BufferBytes, &st.WalBytes}); err != nil {
		return
	}
	s.mu.Lock()
	last := m.sealed
	s.mu.Unlock()
	if st.BufferBytes >= s.o.SealBufferBytes || st.WalBytes >= s.o.SealWALBytes || (st.BufferBytes > 0 && time.Since(last) >= s.o.SealEvery) {
		n := 0
		s.mu.Lock()
		n = m.pending
		s.mu.Unlock()
		if _, err = eng.call(ctx, opMaintain, nil); err == nil {
			s.mu.Lock()
			m.sealed = time.Now()
			m.pending -= min(n, m.pending)
			s.pendTotal -= min(n, s.pendTotal)
			s.mu.Unlock()
		}
	}
}

// DiskBytes is what the databases take on disk now: segments, indexes and logs (the bytes of all files).
func (s *Store) DiskBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, m := range s.m {
		n += dirSize(m.dir)
	}
	return n
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// enforceDisk keeps the bytes the databases take on disk under the limit. The floor hides records, but disk is only
// freed when IMBH drops whole segments, which it does by age and by a size limit of each database; the first has
// days for a unit and the second does not know the other machines. So when the total is over the limit, the
// machine that takes the most is closed and opened again with a smaller limit, and IMBH drops its oldest segments.
// What is dropped is counted again (the floor stays).
func (s *Store) enforceDisk(ctx context.Context) error {
	sizes := map[*mach]int64{}
	var total int64
	for _, m := range s.m {
		n := dirSize(m.dir)
		sizes[m] = n
		total += n
	}
	for guard := 0; total > s.o.MaxBytes && guard < 64; guard++ {
		var big *mach
		for m, n := range sizes {
			if m.users > 0 {
				continue // in use now: next time
			}
			if big == nil || n > sizes[big] || n == sizes[big] && keyLess(m.key, big.key) {
				big = m
			}
		}
		if big == nil || sizes[big] == 0 {
			break
		}
		// down to 90% of the limit, from the biggest, but not by more than half of it at a time
		cut := min(total-s.o.MaxBytes+s.o.MaxBytes/10, sizes[big]/2)
		newSize, err := s.shrink(ctx, big, sizes[big]-cut)
		if err != nil {
			return err
		}
		total += newSize - sizes[big]
		sizes[big] = newSize
	}
	return nil
}

// shrink opens the machine's database with a disk limit of target bytes, lets IMBH apply it, and counts again.
func (s *Store) shrink(ctx context.Context, m *mach, target int64) (int64, error) {
	if err := s.closeEngine(m); err != nil {
		return 0, err
	}
	opts := s.engineOptions(m.dir)
	opts.MaxDiskBytes = uint64(max(target, 1))
	opts.MaintenanceSecs = 0
	eng, err := openEngine(opts)
	if err != nil {
		return 0, err
	}
	_, merr := eng.call(ctx, opMaintain, nil)
	s.total -= m.bytes
	s.records -= m.records
	m.eng = eng
	rerr := s.recount(ctx, m)
	m.eng = nil
	s.total += m.bytes
	s.records += m.records
	cerr := eng.close()
	if err := errors.Join(merr, rerr, cerr); err != nil {
		return 0, err
	}
	if err := s.saveState(m, false); err != nil {
		return 0, err
	}
	return dirSize(m.dir), nil
}

func (s *Store) nextID() (string, error) {
	if s.seq >= s.ceil {
		next := s.ceil + idBlock
		if err := writeFile(filepath.Join(s.o.Dir, "seq"), []byte(strconv.FormatUint(next, 10))); err != nil {
			return "", err
		}
		s.ceil = next
	}
	s.seq++
	return idOf(s.seq), nil
}

func (s *Store) machine(k logstore.Key) (*mach, error) {
	m := s.m[k]
	if m == nil {
		m = &mach{key: k, dir: filepath.Join(s.o.Dir, dirName(k))}
		if err := s.ensureOpen(m); err != nil {
			return nil, err
		}
		s.m[k] = m
		return m, nil
	}
	if err := s.ensureOpen(m); err != nil {
		return nil, err
	}
	return m, nil
}

// Append implements logstore.Store.
func (s *Store) Append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	kept, notKept, err := s.append(ctx, k, recs, cp)
	if err != nil {
		return kept, notKept, err
	}
	// the retention, once the machine's writer lock is let go: the next append of the machine does not wait for it
	return kept, notKept, s.enforce(ctx)
}

func (s *Store) append(ctx context.Context, k logstore.Key, recs []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return nil, 0, logstore.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return nil, 0, err
	}
	// A checkpoint with another machine id than the one the records are of: the machine was made anew under the
	// same name (and its logs were not deleted: the daemon was down, or the store was). Its records are not mixed.
	// The id is the one the daemon gave the machine when it created it. It is never a value from the guest (a
	// hostile guest could then wipe its own logs), and it stays the same when a snapshot is restored: a restore
	// keeps the records (true history).
	if old := s.m[k]; cp != nil && old != nil && old.cp != nil && cp.Guest != "" && old.cp.Guest != "" && cp.Guest != old.cp.Guest {
		d, err := s.deleteLocked(k)
		if err != nil {
			s.mu.Unlock()
			return nil, 0, err
		}
		s.problem(k.Env+"/"+k.Machine, fmt.Sprintf("the machine was created anew under the same name (id %s, was %s): its %d old records were removed", cp.Guest, old.cp.Guest, d.Records), "")
	}
	m, err := s.machine(k)
	if err != nil {
		s.mu.Unlock()
		return nil, 0, err
	}
	m.users++ // not closed meanwhile
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		m.users--
		s.mu.Unlock()
	}()

	// One writer at a time per machine, so that the ids of a machine go into its database in order; other machines
	// go on meanwhile (the store's lock is not held while the database writes and syncs).
	m.wmu.Lock()
	defer m.wmu.Unlock()

	var rows []*logsv1.LogRecord
	kept := make([]api.LogRecord, 0, len(recs))
	var bytes int64
	var lastID uint64
	notKept := 0
	for _, r := range recs {
		size := logstore.Size(r)
		if size > s.o.MaxBytes/2 {
			notKept++
			continue
		}
		id, n, err := s.newID()
		if err != nil {
			return nil, 0, err
		}
		r.ID = id
		lastID = n
		rows = append(rows, recordRow(r, id, size))
		kept = append(kept, r)
		bytes += size
	}
	if cp != nil {
		id, n, err := s.newID()
		if err != nil {
			return nil, 0, err
		}
		lastID = n
		rows = append(rows, checkpointRow(*cp, id, s.o.Now()))
	}
	if len(rows) > 0 {
		req, err := otlpBatch(k.Machine, rows)
		if err != nil {
			return nil, 0, err
		}
		s.mu.Lock()
		eng := m.eng
		s.mu.Unlock()
		if eng == nil {
			return nil, 0, errors.New("the machine's logs were deleted while it was written")
		}
		select {
		case s.ingest <- struct{}{}:
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
		out, err := eng.call(ctx, opIngestLogs, req)
		<-s.ingest
		if err != nil {
			return nil, 0, err
		}
		var rc struct {
			Accepted, Rejected int
			Durable            bool
		}
		_ = json.Unmarshal(out, &rc)
		if rc.Accepted != len(rows) || rc.Rejected != 0 {
			return nil, 0, fmt.Errorf("imbh took %d of %d rows and refused %d", rc.Accepted, len(rows), rc.Rejected)
		}
		if s.o.WAL == "always" && !rc.Durable {
			return nil, 0, errors.New("imbh did not make the append durable")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[k] != m || m.eng == nil {
		return nil, 0, errors.New("the machine's logs were deleted while it was written")
	}
	if len(rows) > 0 {
		cost := batchCostKiB + int(3*bytes/1024) // what the batch holds in memory until it is sealed
		m.pending += cost
		s.pendTotal += cost
		defer s.sealIfTooMany(m)
	}
	if len(kept) > 0 {
		for i, r := range kept {
			if (m.records == 0 && i == 0) || r.ReceivedAt.Before(m.oldest) {
				m.oldest = r.ReceivedAt
			}
			if !m.newest.IsZero() && r.ReceivedAt.Before(m.newest) {
				m.disorder = true
			}
			if r.ReceivedAt.After(m.newest) {
				m.newest = r.ReceivedAt
			}
		}
		m.records += int64(len(kept))
		m.bytes += bytes
		s.records += int64(len(kept))
		s.total += bytes
	}
	if lastID > m.maxID {
		m.maxID = lastID
	}
	if cp != nil {
		c := *cp
		m.cp = &c
	}
	return kept, notKept, nil
}

// newID takes the next id (and the number it is).
func (s *Store) newID() (string, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.nextID()
	return id, s.seq, err
}

// enforce applies the retention: first the age, then the bytes (taking from the machine that holds the most). It is
// called without the store's lock, and the work of the databases (they are asked which records go) is done without
// it too, so that one machine's trim does not stop the writes of the others; one trim runs at a time. What it
// frees is counted from what it hid, not by counting again.
func (s *Store) enforce(ctx context.Context) error {
	s.mu.Lock()
	if s.trimming || s.done {
		s.mu.Unlock()
		return nil
	}
	cut := s.o.Now().Add(-s.o.Retention)
	need := s.total > s.o.MaxBytes
	for _, m := range s.m {
		if m.records > 0 && m.oldest.Before(cut) {
			need = true
		}
	}
	if !need {
		s.mu.Unlock()
		return nil
	}
	s.trimming = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.trimming = false
		s.mu.Unlock()
	}()
	if err := s.enforceAge(ctx, cut); err != nil {
		return err
	}
	return s.enforceBytes(ctx)
}

// pin opens the machine's database and keeps it open (s.mu is taken here); unpin lets it go.
func (s *Store) pin(m *mach) (*engine, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[m.key] != m {
		return nil, "", errors.New("the machine was deleted")
	}
	if err := s.ensureOpen(m); err != nil {
		return nil, "", err
	}
	m.users++
	return m.eng, m.floor, nil
}

func (s *Store) unpin(m *mach) {
	s.mu.Lock()
	m.users--
	s.mu.Unlock()
}

// enforceAge hides the records that were received before cut.
func (s *Store) enforceAge(ctx context.Context, cut time.Time) error {
	s.mu.Lock()
	var ms []*mach
	for _, m := range s.m {
		if m.records > 0 && m.oldest.Before(cut) {
			ms = append(ms, m)
		}
	}
	s.mu.Unlock()
	for _, m := range ms {
		if err := s.trimBefore(ctx, m, cut); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) trimBefore(ctx context.Context, m *mach, cut time.Time) error {
	eng, floor, err := s.pin(m)
	if err != nil {
		return err
	}
	defer s.unpin(m)
	rows, _, err := eng.rows(ctx, `SELECT max(json_get_str(attributes,'id')) AS id FROM logs WHERE json_get_str(attributes,'row')='r' AND json_get_str(attributes,'id') > `+lit(floor)+
		` AND CAST(time AS BIGINT) < `+strconv.FormatInt(cut.UnixNano(), 10), 1)
	if err != nil {
		return err
	}
	var id string
	if len(rows) == 1 {
		_ = json.Unmarshal(rows[0]["id"], &id)
	}
	if !isID(id) {
		return nil
	}
	rows, _, err = eng.rows(ctx, `SELECT count(*) AS n, coalesce(sum(CAST(json_get_str(attributes,'size') AS BIGINT)),0) AS b FROM logs WHERE json_get_str(attributes,'row')='r' AND json_get_str(attributes,'id') > `+
		lit(floor)+` AND json_get_str(attributes,'id') <= `+lit(id), 1)
	if err != nil || len(rows) != 1 {
		return err
	}
	var n, b int64
	_ = json.Unmarshal(rows[0]["n"], &n)
	_ = json.Unmarshal(rows[0]["b"], &b)
	rows, _, err = eng.rows(ctx, `SELECT min(time) AS o FROM logs WHERE json_get_str(attributes,'row')='r' AND json_get_str(attributes,'id') > `+lit(id), 1)
	if err != nil {
		return err
	}
	var oldest time.Time
	if len(rows) == 1 {
		oldest = parseTime(rows[0]["o"])
	}
	return s.hidden(m, id, n, b, oldest)
}

// hidden moves the floor of m to id and takes n records of b bytes out of the counters.
func (s *Store) hidden(m *mach, id string, n, b int64, oldest time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[m.key] != m || id <= m.floor {
		return nil
	}
	if err := writeFile(filepath.Join(m.dir, "floor"), []byte(id)); err != nil {
		return err
	}
	m.floor = id
	n, b = min(n, m.records), min(b, m.bytes)
	m.records -= n
	m.bytes -= b
	s.records -= n
	s.total -= b
	if m.records == 0 {
		m.oldest, m.newest, m.disorder = time.Time{}, time.Time{}, false
	} else if !oldest.IsZero() {
		m.oldest = oldest
	}
	return nil
}

// enforceBytes hides the oldest records of the machine that holds the most, until the store is at 90% of its limit.
func (s *Store) enforceBytes(ctx context.Context) error {
	target := s.o.MaxBytes - s.o.MaxBytes/10
	for guard := 0; guard < 1000; guard++ {
		s.mu.Lock()
		if s.total <= s.o.MaxBytes && (guard == 0 || s.total <= target) {
			s.mu.Unlock()
			return nil
		}
		var big *mach
		for _, m := range s.m {
			if m.records == 0 {
				continue
			}
			if big == nil || m.bytes > big.bytes || m.bytes == big.bytes && keyLess(m.key, big.key) {
				big = m
			}
		}
		need := s.total - target
		s.mu.Unlock()
		if big == nil {
			return nil
		}
		if err := s.trimBytes(ctx, big, need); err != nil {
			return err
		}
	}
	return nil
}

// trimBytes hides the oldest records of m until need bytes are freed (or m has none): one query for as many as the
// average record size says are needed, more if they were smaller.
func (s *Store) trimBytes(ctx context.Context, m *mach, need int64) error {
	eng, floor, err := s.pin(m)
	if err != nil {
		return err
	}
	defer s.unpin(m)
	s.mu.Lock()
	avg := int64(200)
	if m.records > 0 {
		avg = max(m.bytes/m.records, 1)
	}
	s.mu.Unlock()
	var freed, count int64
	last := ""
	var next time.Time
	from := floor
	for freed < need {
		n := min(need-freed, 1<<40)/avg*12/10 + 16
		n = min(n, 50000)
		rows, _, err := eng.rows(ctx, `SELECT json_get_str(attributes,'id') AS id, CAST(json_get_str(attributes,'size') AS BIGINT) AS size, time FROM logs WHERE json_get_str(attributes,'row')='r' AND json_get_str(attributes,'id') > `+
			lit(from)+` ORDER BY json_get_str(attributes,'id') LIMIT `+strconv.FormatInt(n+1, 10), int(n)+1)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for i, r := range rows {
			if i == int(n) { // one more than asked for: the oldest that stays
				next = parseTime(r["time"])
				break
			}
			var sz int64
			var id string
			_ = json.Unmarshal(r["size"], &sz)
			_ = json.Unmarshal(r["id"], &id)
			freed += sz
			count++
			last = id
			from = id
			if freed >= need {
				if i+1 < len(rows) {
					next = parseTime(rows[i+1]["time"])
				}
				break
			}
		}
	}
	if last == "" {
		return nil
	}
	return s.hidden(m, last, count, freed, next)
}

// Checkpoint implements logstore.Store.
func (s *Store) Checkpoint(ctx context.Context, k logstore.Key) (logstore.Checkpoint, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return logstore.Checkpoint{}, false, logstore.ErrClosed
	}
	if m := s.m[k]; m != nil && m.cp != nil {
		return *m.cp, true, nil
	}
	return logstore.Checkpoint{}, false, nil
}

// isDamage tells an error that says the files are bad from one that says the call failed (cancelled, out of time).
func isDamage(err error) bool {
	if err == nil || errors.Is(err, ErrCancelled) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	t := strings.ToLower(err.Error())
	for _, w := range []string{"corrupt", "parquet", "footer", "invalid magic", "unexpected end of file"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}

// checkDamage is called with the error of a read. One bad segment makes every query of the machine fail, for good,
// and IMBH does not say which file it was in a way worth acting on: when the error says the files are bad, the whole
// directory of the machine is set aside (never deleted: a person can still look at it), the problem is reported, and
// the machine's next append starts a new database. The other machines are not touched.
func (s *Store) checkDamage(m *mach, err error) {
	if !isDamage(err) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.m[m.key] != m {
		return
	}
	if m.eng != nil {
		_ = m.eng.close()
		m.eng = nil
		s.open--
		s.pendTotal -= m.pending
		m.pending = 0
	}
	s.dropDamaged(m, "a read failed, the files are damaged: "+err.Error())
}

// A page token is "p<id>": the page went on after (Asc) or before (Desc) the record with that id; the id is also
// where a search that ran out of time stopped (then the page has fewer records than asked for and a Next).
func parsePage(t string) (uint64, bool) {
	if len(t) != 17 || t[0] != 'p' || !isID(t[1:]) {
		return 0, false
	}
	return idNumber(t[1:]), true
}

// minWindow is the fewest ids one query of a search looks at.
const minWindow = 256

// maxWindow is the most ids one query looks at when the windows widen: a window is read to its end, so this bounds
// how far a search can run over its time.
const maxWindow = 1 << 22

// Query implements logstore.Store.
//
// A page is made by looking at windows of ids from the newest (or the oldest) end, each a query of its own, and
// stopping when the page is full. The ids of a machine lie in the segment files in order, and IMBH leaves out the
// files that cannot hold the ones asked for (it reads their statistics, not the rows), so the newest 100 lines cost
// about the same with 5 million lines as with 5 thousand. The first window is sized from the density of the
// machine's ids (about four pages of records); a window that gives too little is followed by one four times as wide.
//
// A search that finds little (a text that is in no line) has to read everything it covers. It stops after
// Options.QueryBudget and hands back what it has, with a Next that continues where it stopped.
//
// Only native columns are read to select and order: flags (0 for a record), observed_time (the id as a number),
// severity_number and body. The JSON of the attributes is read for the rows that are returned, and for the filters
// on unit and boot.
func (s *Store) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = api.LogDefaultPageSize
	}
	limit = min(limit, api.LogMaxPageSize)
	var lo, hi uint64 // ids: lo < id < hi
	hi = math.MaxInt64
	if q.After != "" {
		if !isID(q.After) {
			return logstore.Page{}, fmt.Errorf("%w: after", logstore.ErrBadPage)
		}
		lo = idNumber(q.After)
	}
	if q.Page != "" {
		id, ok := parsePage(q.Page)
		if !ok {
			return logstore.Page{}, logstore.ErrBadPage
		}
		if q.Desc {
			hi = min(hi, id)
		} else {
			lo = max(lo, id)
		}
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return logstore.Page{}, logstore.ErrClosed
	}
	m := s.m[k]
	if m == nil || m.records == 0 {
		s.mu.Unlock()
		return logstore.Page{}, nil
	}
	if err := s.ensureOpen(m); err != nil {
		s.mu.Unlock()
		return logstore.Page{}, err
	}
	m.users++
	eng, floor, records, maxID, mono := m.eng, idNumber(m.floor), m.records, m.maxID, !m.disorder
	oldest, newest := m.oldest, m.newest
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		m.users--
		s.mu.Unlock()
	}()
	lo = max(lo, floor)
	hi = min(hi, maxID+1)
	f := q.Filter
	if (!f.Since.IsZero() && !f.Since.Before(newest.Add(time.Nanosecond))) || (!f.Until.IsZero() && !f.Until.After(oldest)) {
		return logstore.Page{}, nil
	}
	const idc = `CAST(observed_time AS BIGINT)`
	fail := func(err error) (logstore.Page, error) {
		s.checkDamage(m, err)
		return logstore.Page{}, err
	}
	// While the times of the records grow with their ids, a time bound is an id bound: the id of the last record
	// before Since, the first one from Until.
	if mono && !f.Since.IsZero() && f.Since.After(oldest) {
		rows, _, err := eng.rows(ctx, `SELECT max(`+idc+`) AS i FROM logs WHERE flags = 0 AND CAST(time AS BIGINT) < `+strconv.FormatInt(f.Since.UnixNano(), 10), 1)
		if err != nil {
			return fail(err)
		}
		if len(rows) == 1 {
			var n *int64
			if json.Unmarshal(rows[0]["i"], &n) == nil && n != nil {
				lo = max(lo, uint64(*n))
			}
		}
	}
	if mono && !f.Until.IsZero() && f.Until.Before(newest) {
		rows, _, err := eng.rows(ctx, `SELECT min(`+idc+`) AS i FROM logs WHERE flags = 0 AND CAST(time AS BIGINT) >= `+strconv.FormatInt(f.Until.UnixNano(), 10), 1)
		if err != nil {
			return fail(err)
		}
		if len(rows) == 1 {
			var n *int64
			if json.Unmarshal(rows[0]["i"], &n) == nil && n != nil {
				hi = min(hi, uint64(*n))
			}
		}
	}
	if hi <= lo+1 {
		return logstore.Page{}, nil
	}
	// the ids of the machine are spread over the ids of all the machines: records in maxID ids, about
	width := uint64(minWindow)
	if records > 0 {
		width = max(uint64(float64(maxID)/float64(records)*float64(4*limit)), minWindow)
	}

	var where []string
	if !f.Since.IsZero() {
		where = append(where, `CAST(time AS BIGINT) >= `+strconv.FormatInt(f.Since.UnixNano(), 10))
	}
	if !f.Until.IsZero() {
		where = append(where, `CAST(time AS BIGINT) < `+strconv.FormatInt(f.Until.UnixNano(), 10))
	}
	if f.Text != "" {
		where = append(where, `strpos(lower(body), lower(`+lit(f.Text)+`)) > 0`)
	}
	if f.MinSeverity != nil {
		// a record without a severity (a gap) passes: its number is 0 or null; the more severe, the higher the number
		rank := min(max(*f.MinSeverity, 0), len(otlpSeverity)-1)
		where = append(where, `(coalesce(severity_number,0) = 0 OR severity_number >= `+strconv.Itoa(int(otlpSeverity[rank]))+`)`)
	}
	if f.Unit != "" {
		where = append(where, `json_get_str(attributes,'ukey') = `+lit(f.Unit))
	}
	if f.Boot != "" {
		where = append(where, `json_get_str(attributes,'boot') = `+lit(f.Boot))
	}
	if f.Trace != "" {
		where = append(where, `json_get_str(attributes,'tid') = `+lit(f.Trace))
	}
	switch f.Source {
	case api.LogFromOTLP:
		where = append(where, `json_get_str(attributes,'src') = 'otlp'`)
	case api.LogFromJournal:
		where = append(where, `coalesce(json_get_str(attributes,'src'),'') <> 'otlp'`)
	}
	order := "ASC"
	if q.Desc {
		order = "DESC"
	}
	window := func(wctx context.Context, a, b uint64, need int) ([]api.LogRecord, error) { // a < id < b
		w := append([]string{`flags = 0`, idc + ` > ` + strconv.FormatUint(a, 10), idc + ` < ` + strconv.FormatUint(b, 10)}, where...)
		sql := `SELECT time, body, attributes FROM logs WHERE ` + strings.Join(w, " AND ") + ` ORDER BY observed_time ` + order + ` LIMIT ` + strconv.Itoa(need)
		rows, _, err := eng.rows(wctx, sql, need)
		if err != nil {
			return nil, err
		}
		out := make([]api.LogRecord, len(rows))
		for i, row := range rows {
			out[i] = decodeRecord(row)
		}
		return out, nil
	}
	deadline := time.Now().Add(s.o.QueryBudget)
	var out []api.LogRecord
	cur := hi // Desc: ids from cur up are covered; Asc: ids up to cur
	if !q.Desc {
		cur = lo
	}
	stopped := false
	for windows := 0; len(out) <= limit; windows++ {
		if q.Desc && cur <= lo+1 || !q.Desc && cur+1 >= hi {
			break
		}
		if windows > 0 && time.Now().After(deadline) {
			stopped = true
			break
		}
		a, b := cur, min(cur+width+1, hi) // Asc: cur < id < b
		next := b - 1
		if q.Desc {
			a, b = max(lo, cur-min(cur, width+1)), cur
			next = a + 1
		}
		wctx, cancel := context.WithTimeout(ctx, max(2*s.o.QueryBudget, 30*time.Second))
		need := limit + 1 - len(out)
		recs, err := window(wctx, a, b, need)
		werr := wctx.Err()
		cancel()
		if err != nil {
			if ctx.Err() == nil && errors.Is(werr, context.DeadlineExceeded) { // our own time limit
				if windows == 0 {
					return logstore.Page{}, errors.New("the search took too long")
				}
				stopped = true
				break
			}
			return fail(err)
		}
		out = append(out, recs...)
		cur = next
		if len(recs) < need {
			width = min(width*4, max(width, maxWindow))
		}
	}
	p := logstore.Page{}
	switch {
	case len(out) > limit:
		out = out[:limit]
		p.Next = "p" + out[limit-1].ID
		p.SearchedTo = out[limit-1].ReceivedAt
	case stopped:
		p.Next = "p" + idOf(cur)
		p.SearchedTo = s.searchedTo(ctx, eng, cur, q.Desc)
	}
	p.Records = out
	return p, nil
}

// searchedTo is the time of the record the search looked at last (the one next to the id where it stopped): how far
// it has got, for a page that stopped for want of time. Zero when it cannot tell.
func (s *Store) searchedTo(ctx context.Context, eng *engine, cur uint64, desc bool) time.Time {
	const idc = `CAST(observed_time AS BIGINT)`
	sql := `SELECT time FROM logs WHERE flags = 0 AND ` + idc + ` >= ` + strconv.FormatUint(cur, 10) + ` AND ` + idc + ` < ` + strconv.FormatUint(cur+maxWindow, 10) + ` ORDER BY observed_time ASC LIMIT 1`
	if !desc { // cur is the last id covered
		sql = `SELECT time FROM logs WHERE flags = 0 AND ` + idc + ` <= ` + strconv.FormatUint(cur, 10) + ` AND ` + idc + ` > ` + strconv.FormatUint(cur-min(cur, maxWindow), 10) + ` ORDER BY observed_time DESC LIMIT 1`
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, _, err := eng.rows(wctx, sql, 1)
	if err != nil || len(rows) != 1 {
		return time.Time{}
	}
	return parseTime(rows[0]["time"])
}

// DeleteMachine implements logstore.Store. The directory is moved to trash/ first (one atomic step: from then on
// the machine is gone, and a later Append starts a new one), then removed; a crash in between leaves the trash,
// which is removed at the next start.
func (s *Store) DeleteMachine(ctx context.Context, k logstore.Key) (logstore.Deleted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return logstore.Deleted{}, logstore.ErrClosed
	}
	return s.deleteLocked(k)
}

func (s *Store) deleteLocked(k logstore.Key) (logstore.Deleted, error) {
	m := s.m[k]
	if m == nil {
		return logstore.Deleted{}, nil
	}
	d := logstore.Deleted{Records: m.records, Bytes: m.bytes}
	if m.eng != nil {
		_ = m.eng.close()
		m.eng = nil
		s.open--
		s.pendTotal -= m.pending
		m.pending = 0
	}
	trash := filepath.Join(s.o.Dir, "trash")
	if err := os.MkdirAll(trash, 0o700); err != nil {
		return logstore.Deleted{}, err
	}
	if err := os.Rename(m.dir, filepath.Join(trash, fmt.Sprintf("%s-%d", filepath.Base(m.dir), time.Now().UnixNano()))); err != nil {
		return logstore.Deleted{}, err
	}
	syncDir(s.o.Dir)
	syncDir(trash)
	s.total -= m.bytes
	s.records -= m.records
	delete(s.m, k)
	_ = os.RemoveAll(trash)
	return d, nil
}

// MachineUsage implements logstore.Store.
func (s *Store) MachineUsage(ctx context.Context, k logstore.Key) (logstore.MachineUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return logstore.MachineUsage{}, logstore.ErrClosed
	}
	m := s.m[k]
	if m == nil || m.records == 0 {
		return logstore.MachineUsage{}, nil
	}
	return logstore.MachineUsage{Records: m.records, Bytes: m.bytes, Oldest: m.oldest, Newest: m.newest}, nil
}

// Usage implements logstore.Store.
func (s *Store) Usage(ctx context.Context) (api.LogStoreUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return api.LogStoreUsage{}, logstore.ErrClosed
	}
	u := api.LogStoreUsage{Bytes: s.total, LimitBytes: s.o.MaxBytes, Records: s.records, RetentionHours: int(s.o.Retention / time.Hour)}
	var oldest time.Time
	for _, m := range s.m {
		if m.records > 0 && (oldest.IsZero() || m.oldest.Before(oldest)) {
			oldest = m.oldest
		}
	}
	if !oldest.IsZero() {
		u.Oldest = &oldest
	}
	return u, nil
}

// Stats says how the store is, for the program's status and the tests.
type Stats struct {
	Machines, Open int
	Problems       int
}

// Stats returns the number of machines, of open databases and of problems found.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Machines: len(s.m), Open: s.open, Problems: len(s.problems)}
}

// Problems lists what was found damaged and set aside (the last 1000).
func (s *Store) Problems() []Problem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Problem(nil), s.problems...)
}

// Maintain runs the retention of every machine's database, also of those that are closed (they are opened one
// at a time). IMBH drops whole segments that are past their age, so this is what makes the disk follow the
// retention for machines that nobody writes to. The program runs it once a day.
func (s *Store) Maintain(ctx context.Context) error {
	s.mu.Lock()
	var ms []*mach
	for _, m := range s.m {
		ms = append(ms, m)
	}
	s.mu.Unlock()
	sort.Slice(ms, func(i, j int) bool { return keyLess(ms[i].key, ms[j].key) })
	var errs []error
	for _, m := range ms {
		s.mu.Lock()
		if s.done || s.m[m.key] != m {
			s.mu.Unlock()
			continue
		}
		was := m.eng != nil
		err := s.ensureOpen(m)
		if err == nil {
			_, err = m.eng.call(ctx, opMaintain, nil)
			m.sealed = time.Now()
			s.pendTotal -= min(m.pending, s.pendTotal)
			m.pending = 0
		}
		if err == nil && !was && m.users == 0 {
			s.evict(m)
		}
		s.mu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", m.key.Env, m.key.Machine, err))
		}
	}
	return errors.Join(errs...)
}

// Close implements logstore.Store. The databases are closed at the same time: each takes up to a second.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return nil
	}
	s.done = true
	close(s.stop)
	var (
		wg   sync.WaitGroup
		emu  sync.Mutex
		errs []error
		sem  = make(chan struct{}, 32)
	)
	for _, m := range s.m {
		if m.closing != nil {
			ch := m.closing
			wg.Add(1)
			go func() { defer wg.Done(); <-ch }()
		}
		if m.eng == nil {
			continue
		}
		eng, st, dir := m.eng, s.stateOf(m, false), m.dir
		m.eng = nil
		s.open--
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			err := eng.close()
			if err == nil {
				err = writeFile(filepath.Join(dir, "state.json"), st)
			}
			if err != nil {
				emu.Lock()
				errs = append(errs, err)
				emu.Unlock()
			}
		}()
	}
	s.mu.Unlock()
	wg.Wait()
	s.wg.Wait()
	return errors.Join(errs...)
}

func keyLess(a, b logstore.Key) bool { return a.Env+"/"+a.Machine < b.Env+"/"+b.Machine }
