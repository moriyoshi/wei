package metrics

import (
	"errors"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

const (
	rawStep  = int64(api.MetricsRawStep)    // seconds
	rollStep = int64(api.MetricsRollupStep) // seconds
	// An hour, and a little more: a window of an hour that was asked for a moment
	// ago is still in it.
	rawSlots  = int(api.MetricsRawKept/(api.MetricsRawStep*time.Second)) + 16
	rollSlots = int(api.MetricsRollupKept / (api.MetricsRollupStep * time.Second))
	perMinute = int(rollStep / rawStep)
	// MaxRestarts is how many starts of a machine are remembered.
	maxRestarts = 64
)

// Key names a machine.
type Key struct{ Env, Machine string }

// Options of a Store. Zero values take the defaults.
type Options struct {
	// MaxMachines bounds the memory: a store keeps the figures of at most this
	// many machines, and drops the one that was sampled longest ago to make
	// room (default 256, about 40 MiB in all).
	MaxMachines int
	// MaxStep is the longest time between two readings that still makes a
	// rate; a rate across a longer time is not made (default 10 minutes).
	MaxStep time.Duration
	// Skew is how much the wall clock may differ from the monotonic one
	// between two readings before the time between them is a break: a host
	// that was suspended, or a clock that was set (default 5 seconds).
	Skew time.Duration
	// Now gives the time for the queries that don't say (default time.Now).
	Now func() time.Time
}

// Store keeps the figures of machines.
type Store struct {
	mu sync.Mutex
	o  Options
	m  map[Key]*machine
}

// New returns an empty store.
func New(o Options) *Store {
	if o.MaxMachines <= 0 {
		o.MaxMachines = 256
	}
	if o.MaxStep <= 0 {
		o.MaxStep = 10 * time.Minute
	}
	if o.Skew <= 0 {
		o.Skew = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Store{o: o, m: map[Key]*machine{}}
}

type rawCell struct {
	slot int64 // time/rawStep, rounded down; 0: empty
	v    [nFigures]float32
}

type rollCell struct {
	minute int64 // time/rollStep; 0: empty
	mean   [nFigures]float32
	max    [nFigures]float32
	n      [nFigures]uint8 // raw values in the mean
}

type machine struct {
	gen   string
	since time.Time

	// What the last reading was, for the rates of the next.
	havePrev   bool
	prevAt     time.Time
	prevMono   time.Duration
	prevBoot   time.Time
	prevSource string
	prev       [nFigures]float64
	lastWall   time.Time

	last     [nFigures]float64 // the latest values, rates made
	lastAt   time.Time
	missing  map[figure]string
	notes    map[figure]string
	restarts []int64

	raw  [rawSlots]rawCell
	roll [rollSlots]rollCell
}

var nan = math.NaN()

func ok(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// maxFigure is the most a reading's figure, or a rate made from two, may be.
// The figures are what guests say of themselves (through Incus), and a sum or
// a mean of numbers near the limit of a float is Inf, which is no number.
const maxFigure = 1 << 60

// Add takes a reading of a machine. gen says which incarnation of the machine it
// is (an instance's identity): a change drops what was kept, because a machine
// made again is a new series. It reports whether the reading was used: one that
// is no later than the one before (a copy that Incus had cached) is not.
func (s *Store) Add(k Key, gen string, r Reading) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.m[k]
	if m != nil && m.gen != gen {
		delete(s.m, k)
		m = nil
	}
	if m == nil {
		if len(s.m) >= s.o.MaxMachines {
			s.evictLocked()
		}
		m = &machine{gen: gen, since: r.At.Round(0), missing: map[figure]string{}}
		for i := range m.last {
			m.last[i] = nan
			m.prev[i] = nan
		}
		s.m[k] = m
	}
	return m.add(&s.o, r)
}

func (s *Store) evictLocked() {
	var oldest Key
	var at time.Time
	first := true
	for k, m := range s.m {
		if first || m.lastAt.Before(at) {
			oldest, at, first = k, m.lastAt, false
		}
	}
	if !first {
		delete(s.m, oldest)
	}
}

// Forget drops a machine's figures.
func (s *Store) Forget(k Key) {
	s.mu.Lock()
	delete(s.m, k)
	s.mu.Unlock()
}

// Retain drops the figures of every machine that is not in keep.
func (s *Store) Retain(keep map[Key]bool) {
	s.mu.Lock()
	for k := range s.m {
		if !keep[k] {
			delete(s.m, k)
		}
	}
	s.mu.Unlock()
}

// Len is the number of machines kept.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

// Bytes is the memory the figures take at most: what a store of this many
// machines holds, whatever was added.
func Bytes(machines int) int {
	return machines * (rawSlots*(8+4*int(nFigures)) + rollSlots*(8+4*int(nFigures)*2+int(nFigures)) + 1024)
}

// slotOf is the 15 seconds that a reading falls in, by its start: a slot's time
// is never later than the reading's, so the newest reading is always within a
// query that ends now (rounding would put one up to 7 seconds in the future,
// out of sight until the next slot began).
func slotOf(t time.Time) int64 {
	return int64(math.Floor(float64(t.UnixNano()) / 1e9 / float64(rawStep)))
}

func (m *machine) add(o *Options, r Reading) bool {
	wall := r.At.Round(0)
	cont := m.havePrev
	var dt float64
	if cont {
		w := wall.Sub(m.prevAt)
		d := w
		if r.Mono != 0 && m.prevMono != 0 {
			d = r.Mono - m.prevMono
		}
		if d <= 0 {
			return false
		}
		dt = d.Seconds()
		switch {
		case r.Source != m.prevSource:
			cont = false
		case !r.Boot.IsZero() && !m.prevBoot.IsZero() && absDur(r.Boot.Sub(m.prevBoot)) > 2*time.Second:
			cont = false
			m.restart(wall)
		case d > o.MaxStep:
			cont = false
		case absDur(w-d) > o.Skew:
			cont = false // a suspended host, or a clock that was set
		}
		if wall.Before(m.lastWall) {
			// The clock went back: what was kept for later is from a clock that
			// was wrong, and would be overwritten in the wrong places.
			m.purgeAfter(slotOf(wall))
		}
	}

	var vals [nFigures]float64
	for i := range vals {
		vals[i] = nan
	}
	reset := false
	for f := figure(0); f < nFigures; f++ {
		v := r.value(f)
		if !ok(v) || v < 0 || v > maxFigure {
			v = nan
		}
		if !figures[f].rate {
			vals[f] = v
			continue
		}
		if cont && ok(v) && ok(m.prev[f]) {
			if v < m.prev[f] {
				reset = true
			} else {
				vals[f] = (v - m.prev[f]) / dt
				if !ok(vals[f]) || vals[f] > maxFigure {
					vals[f] = nan
				}
			}
		}
		m.prev[f] = v
	}
	if reset {
		// Some counter started again: the machine did; no rate of this step is
		// to be trusted, and the next step has this reading as its baseline.
		for f := figure(0); f < nFigures; f++ {
			if figures[f].rate {
				vals[f] = nan
			}
		}
		m.restart(wall)
	}
	m.havePrev, m.prevAt, m.prevMono, m.prevBoot, m.prevSource = true, wall, r.Mono, r.Boot, r.Source
	m.lastWall = wall

	for f := figure(0); f < nFigures; f++ {
		m.last[f] = vals[f]
	}
	m.lastAt = wall
	m.missing = map[figure]string{}
	for f, why := range r.Missing {
		if why != "" {
			m.missing[f] = why
		}
	}
	m.notes = r.Notes
	m.store(slotOf(wall), vals)
	return true
}

func (m *machine) restart(at time.Time) {
	t := at.Unix()
	if n := len(m.restarts); n > 0 && m.restarts[n-1] == t {
		return
	}
	m.restarts = append(m.restarts, t)
	if len(m.restarts) > maxRestarts {
		m.restarts = append(m.restarts[:0], m.restarts[len(m.restarts)-maxRestarts:]...)
	}
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func (m *machine) purgeAfter(slot int64) {
	for i := range m.raw {
		if m.raw[i].slot > slot {
			m.raw[i] = rawCell{}
		}
	}
	for i := range m.roll {
		if m.roll[i].minute > slot*rawStep/rollStep {
			m.roll[i] = rollCell{}
		}
	}
}

func (m *machine) store(slot int64, vals [nFigures]float64) {
	c := &m.raw[int(((slot%int64(rawSlots))+int64(rawSlots))%int64(rawSlots))]
	c.slot = slot
	for f := range vals {
		if ok(vals[f]) {
			c.v[f] = float32(vals[f])
		} else {
			c.v[f] = float32(nan)
		}
	}
	// The minute is made again from its raw values, so that a second reading in
	// a slot is not counted twice.
	minute := slot * rawStep / rollStep
	first := minute * rollStep / rawStep
	rc := &m.roll[int(((minute%int64(rollSlots))+int64(rollSlots))%int64(rollSlots))]
	*rc = rollCell{minute: minute}
	for f := 0; f < int(nFigures); f++ {
		var sum float64
		var n int
		mx := math.Inf(-1)
		for j := 0; j < perMinute; j++ {
			s := first + int64(j)
			cc := &m.raw[int(((s%int64(rawSlots))+int64(rawSlots))%int64(rawSlots))]
			if cc.slot != s || math.IsNaN(float64(cc.v[f])) {
				continue
			}
			v := float64(cc.v[f])
			sum += v
			n++
			mx = math.Max(mx, v)
		}
		if n == 0 {
			rc.mean[f], rc.max[f] = float32(nan), float32(nan)
			continue
		}
		rc.mean[f], rc.max[f], rc.n[f] = float32(sum/float64(n)), float32(mx), uint8(n)
	}
}

// ErrTooManyPoints: the window has more points than an answer may.
var ErrTooManyPoints = errors.New("the window has too many points for the step")

// Result is what a query answers: the parts of api.MachineMetrics that the
// store knows.
type Result struct {
	Start, End   time.Time
	StepSeconds  int
	Times        []int64
	Series       []api.MetricSeries
	Unavailable  []api.MetricUnavailable
	Restarts     []int64
	HistorySince time.Time
}

// Query gives the series of a machine from since to until. step is what was
// asked for in seconds (0: the default); the answer's step may be more.
func (s *Store) Query(k Key, since, until time.Time, step int) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.m[k]
	if m == nil {
		m = &machine{missing: map[figure]string{}} // nothing is kept: an answer with no values
	}
	now := s.o.Now()
	if until.IsZero() || until.After(now) {
		until = now
	}
	if since.IsZero() {
		since = until.Add(-time.Hour)
	}
	// The oldest minute that can be asked for is a minute short of the 24 hours
	// that are kept, so that a day has at most MetricsMaxPoints points.
	if oldest := now.Add(-api.MetricsRollupKept + time.Minute); since.Before(oldest) {
		since = oldest
	}
	if !since.Before(until) {
		since = until.Add(-time.Second)
	}
	useRoll := since.Before(now.Add(-api.MetricsRawKept-time.Minute)) || step >= int(rollStep)
	if step <= 0 {
		step = int(rawStep)
		if useRoll {
			step = int(rollStep)
		}
	}
	unit := rawStep
	if useRoll {
		unit = rollStep
	}
	st := int64(step)
	if st < unit {
		st = unit
	}
	st = (st + unit - 1) / unit * unit
	t0 := since.Unix() / st * st
	n := int((until.Unix()-t0)/st) + 1
	if n > api.MetricsMaxPoints {
		return Result{}, ErrTooManyPoints
	}
	res := Result{Start: since, End: until, StepSeconds: int(st), Restarts: []int64{}, HistorySince: m.since}
	res.Times = make([]int64, n)
	for j := range res.Times {
		res.Times[j] = t0 + int64(j)*st
	}
	for _, r := range m.restarts {
		if r >= since.Unix() && r <= until.Unix() {
			res.Restarts = append(res.Restarts, r)
		}
	}
	for f := figure(0); f < nFigures; f++ {
		vals := make([]api.MetricValue, n)
		maxs := make([]api.MetricValue, n)
		any := false
		for j := range vals {
			var mean, mx float64
			var ok bool
			if useRoll {
				mean, mx, ok = m.aggRoll(f, res.Times[j], res.Times[j]+st)
			} else {
				mean, mx, ok = m.aggRaw(f, res.Times[j], res.Times[j]+st)
			}
			if !ok {
				vals[j], maxs[j] = api.NoMetric, api.NoMetric
				continue
			}
			any = true
			vals[j], maxs[j] = api.MetricValue(mean), api.MetricValue(mx)
		}
		why := m.missing[group(f)]
		fi := figures[f]
		if !any {
			if why != "" && !isLimit(f) {
				res.Unavailable = append(res.Unavailable, api.MetricUnavailable{Name: fi.name, Attributes: fi.attrs, Reason: why})
			}
			continue
		}
		desc := fi.desc
		if n := m.notes[group(f)]; n != "" && !isLimit(f) {
			desc += " (" + n + ")"
		}
		ser := api.MetricSeries{Name: fi.name, Unit: fi.unit, Description: desc, Attributes: fi.attrs, Values: vals}
		if st > rawStep {
			ser.Max = maxs
		}
		res.Series = append(res.Series, ser)
		if why != "" && !isLimit(f) && !ok(m.last[f]) {
			res.Unavailable = append(res.Unavailable, api.MetricUnavailable{Name: fi.name, Attributes: fi.attrs, Reason: why})
		}
	}
	if res.Unavailable == nil {
		res.Unavailable = []api.MetricUnavailable{}
	}
	sort.SliceStable(res.Unavailable, func(i, j int) bool { return res.Unavailable[i].Name < res.Unavailable[j].Name })
	return res, nil
}

func isLimit(f figure) bool { return f == fCPULimit || f == fMemLimit || f == fFSLimit }

// group is the figure that carries the reason for f.
func group(f figure) figure {
	switch f {
	case fCPULimit:
		return fCPU
	case fMemCached, fMemLimit:
		return fMemUsed
	case fFSLimit:
		return fFSUsed
	}
	return f
}

func (m *machine) aggRaw(f figure, from, to int64) (mean, mx float64, have bool) {
	var sum float64
	var n int
	mx = math.Inf(-1)
	for t := from; t < to; t += rawStep {
		// The first slot whose start is at or after t (t is on a slot boundary).
		s := (t + rawStep - 1) / rawStep
		if s*rawStep >= to {
			break
		}
		c := &m.raw[int(((s%int64(rawSlots))+int64(rawSlots))%int64(rawSlots))]
		if c.slot != s || math.IsNaN(float64(c.v[f])) {
			continue
		}
		v := float64(c.v[f])
		sum += v
		n++
		mx = math.Max(mx, v)
	}
	if n == 0 {
		return 0, 0, false
	}
	return sum / float64(n), mx, true
}

func (m *machine) aggRoll(f figure, from, to int64) (mean, mx float64, have bool) {
	var sum, cnt float64
	mx = math.Inf(-1)
	for t := from; t < to; t += rollStep {
		minute := t / rollStep
		c := &m.roll[int(((minute%int64(rollSlots))+int64(rollSlots))%int64(rollSlots))]
		if c.minute != minute || c.n[f] == 0 {
			continue
		}
		sum += float64(c.mean[f]) * float64(c.n[f])
		cnt += float64(c.n[f])
		mx = math.Max(mx, float64(c.max[f]))
	}
	if cnt == 0 {
		return 0, 0, false
	}
	return sum / cnt, mx, true
}

// Latest is the last sample of a machine.
type Latest struct {
	At          time.Time
	Values      []api.MetricLatest
	Unavailable []api.MetricUnavailable
	HaveAny     bool
}

// Latest gives what the last reading of a machine said.
func (s *Store) Latest(k Key) (Latest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.m[k]
	if m == nil || m.lastAt.IsZero() {
		return Latest{}, false
	}
	l := Latest{At: m.lastAt, Values: []api.MetricLatest{}, Unavailable: []api.MetricUnavailable{}}
	for f := figure(0); f < nFigures; f++ {
		fi := figures[f]
		if ok(m.last[f]) {
			l.Values = append(l.Values, api.MetricLatest{Name: fi.name, Unit: fi.unit, Attributes: fi.attrs, Value: api.MetricValue(m.last[f])})
			l.HaveAny = true
		} else if why := m.missing[group(f)]; why != "" && !isLimit(f) {
			l.Unavailable = append(l.Unavailable, api.MetricUnavailable{Name: fi.name, Attributes: fi.attrs, Reason: why})
		}
	}
	return l, true
}

// Since is when figures began to be kept for a machine.
func (s *Store) Since(k Key) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.m[k]; m != nil {
		return m.since, true
	}
	return time.Time{}, false
}
