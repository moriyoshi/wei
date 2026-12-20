package metrics

import (
	"encoding/json"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

var epoch = time.Unix(1_800_000_000, 0) // a multiple of a minute

type clock struct{ wall, mono time.Duration }

// reading at the clock's time with the given counters.
func (c clock) reading(cpu, rx float64) Reading {
	r := NewReading(epoch.Add(c.wall))
	r.Mono = c.mono + time.Hour // never zero
	r.CPUTime, r.NetRx, r.NetTx = cpu, rx, rx/2
	r.MemUsed, r.MemCached = 1e9, 2e8
	return r
}

func (c *clock) tick(d time.Duration) { c.wall += d; c.mono += d }

func newStore(t *testing.T, o Options) (*Store, *clock) {
	t.Helper()
	c := &clock{}
	o.Now = func() time.Time { return epoch.Add(c.wall) }
	return New(o), c
}

var k1 = Key{"e", "m"}

// series gives the values of a series; none when it has no series (a figure
// that has no value in the window has none).
func series(t *testing.T, r Result, name string, attrs map[string]string) []api.MetricValue {
	t.Helper()
outer:
	for _, s := range r.Series {
		if s.Name != name {
			continue
		}
		for k, v := range attrs {
			if s.Attributes[k] != v {
				continue outer
			}
		}
		return s.Values
	}
	none := make([]api.MetricValue, len(r.Times))
	for i := range none {
		none[i] = api.NoMetric
	}
	return none
}

func lastValue(vs []api.MetricValue) float64 {
	for i := len(vs) - 1; i >= 0; i-- {
		if vs[i].Has() {
			return float64(vs[i])
		}
	}
	return math.NaN()
}

func TestARateIsTheCounterOverTheTime(t *testing.T) {
	s, c := newStore(t, Options{})
	s.Add(k1, "g", c.reading(10, 1000))
	c.tick(15 * time.Second)
	s.Add(k1, "g", c.reading(10+7.5, 1000+15*2000))
	r, err := s.Query(k1, epoch, epoch.Add(c.wall), 15)
	if err != nil {
		t.Fatal(err)
	}
	if got := lastValue(series(t, r, api.MetricCPUUsage, nil)); math.Abs(got-0.5) > 1e-6 {
		t.Errorf("cpu %v", got)
	}
	if got := lastValue(series(t, r, api.MetricNetworkIO, map[string]string{"direction": "receive"})); math.Abs(got-2000) > 1e-3 {
		t.Errorf("rx %v", got)
	}
	// The first reading has no rate: there was nothing before it.
	if v := series(t, r, api.MetricCPUUsage, nil)[0]; v.Has() {
		t.Errorf("a rate from nothing: %v", v)
	}
	// A gauge is there at once.
	if got := series(t, r, api.MetricMemoryUsage, nil)[0]; got != 1e9 {
		t.Errorf("memory %v", got)
	}
}

func TestACounterThatStartsAgainIsABreakNotANegativeRate(t *testing.T) {
	s, c := newStore(t, Options{})
	s.Add(k1, "g", c.reading(100, 1e6))
	c.tick(15 * time.Second)
	s.Add(k1, "g", c.reading(101, 1e6+1500))
	c.tick(15 * time.Second)
	s.Add(k1, "g", c.reading(0.5, 300)) // the machine restarted
	c.tick(15 * time.Second)
	s.Add(k1, "g", c.reading(1.5, 300+1500))
	r, _ := s.Query(k1, epoch, epoch.Add(c.wall), 15)
	cpu := series(t, r, api.MetricCPUUsage, nil)
	want := []bool{false, true, false, true}
	for i, w := range want {
		if cpu[i].Has() != w {
			t.Fatalf("point %d has a value: %v, want %v (%v)", i, cpu[i].Has(), w, cpu)
		}
		if cpu[i].Has() && cpu[i] < 0 {
			t.Fatalf("negative rate %v", cpu[i])
		}
	}
	if len(r.Restarts) != 1 || r.Restarts[0] != epoch.Unix()+30 {
		t.Errorf("restarts %v", r.Restarts)
	}
	// What did not start again goes on.
	if mem := series(t, r, api.MetricMemoryUsage, nil); !mem[2].Has() {
		t.Error("a gauge has a gap at a restart")
	}
}

func TestAChangeOfBootTimeOrSourceStartsAnew(t *testing.T) {
	for name, mut := range map[string]func(*Reading){
		"boot":   func(r *Reading) { r.Boot = epoch.Add(time.Minute) },
		"source": func(r *Reading) { r.Source = "host" },
	} {
		s, c := newStore(t, Options{})
		a := c.reading(10, 100)
		a.Boot, a.Source = epoch, "guest"
		s.Add(k1, "g", a)
		c.tick(15 * time.Second)
		b := c.reading(20, 200) // more than before: only the boot or the source tells
		b.Boot, b.Source = epoch, "guest"
		mut(&b)
		s.Add(k1, "g", b)
		r, _ := s.Query(k1, epoch, epoch.Add(c.wall), 15)
		if v := series(t, r, api.MetricCPUUsage, nil); v[1].Has() {
			t.Errorf("%s: a rate across the change: %v", name, v)
		}
	}
}

func TestASuspendedHostOrAClockThatWasSetIsABreakNeverASpike(t *testing.T) {
	for name, jump := range map[string]struct{ wall, mono time.Duration }{
		"suspended: the wall clock went on":       {8 * time.Hour, 15 * time.Second},
		"the clock was set forward":               {20 * time.Minute, 15 * time.Second},
		"the clock was set back":                  {-time.Hour, 15 * time.Second},
		"a long time without a sample":            {time.Hour, time.Hour},
		"a long time on the monotonic clock only": {15 * time.Second, 3 * time.Hour},
	} {
		s, c := newStore(t, Options{})
		s.Add(k1, "g", c.reading(10, 100))
		c.tick(15 * time.Second)
		s.Add(k1, "g", c.reading(10.5, 100+15*1000)) // 1000 B/s
		c.wall += jump.wall
		c.mono += jump.mono
		s.Add(k1, "g", c.reading(11, 100+15*1000+1e6))
		c.tick(15 * time.Second)
		s.Add(k1, "g", c.reading(11.5, 100+30*1000+1e6)) // 1000 B/s again
		r, err := s.Query(k1, epoch.Add(c.wall).Add(-20*time.Hour), epoch.Add(c.wall).Add(time.Minute), 60)
		if err != nil {
			t.Fatal(name, err)
		}
		for _, sr := range r.Series {
			if sr.Name != api.MetricNetworkIO || sr.Attributes["direction"] != "receive" {
				continue
			}
			for i, v := range sr.Max {
				if v.Has() && v > 1500 {
					t.Errorf("%s: a spike of %v at point %d", name, v, i)
				}
			}
		}
	}
}

func TestAReadingNoLaterThanTheLastIsLeftOut(t *testing.T) {
	s, c := newStore(t, Options{})
	if !s.Add(k1, "g", c.reading(1, 1)) {
		t.Fatal("first")
	}
	if s.Add(k1, "g", c.reading(2, 2)) { // the same moment: Incus answered from its cache
		t.Fatal("a reading of the same moment was used")
	}
	c.tick(15 * time.Second)
	if !s.Add(k1, "g", c.reading(2, 2)) {
		t.Fatal("a later one")
	}
}

func TestAMachineMadeAgainIsANewSeries(t *testing.T) {
	s, c := newStore(t, Options{})
	s.Add(k1, "one", c.reading(1000, 1e9))
	c.tick(15 * time.Second)
	s.Add(k1, "one", c.reading(1001, 1e9+1))
	c.tick(15 * time.Second)
	s.Add(k1, "two", c.reading(2, 2)) // same name, another instance
	if since, _ := s.Since(k1); !since.Equal(epoch.Add(c.wall)) {
		t.Errorf("the history of the old machine was kept: since %v", since)
	}
	r, _ := s.Query(k1, epoch, epoch.Add(c.wall), 15)
	for _, v := range series(t, r, api.MetricCPUUsage, nil) {
		if v.Has() {
			t.Fatalf("a rate from the old machine's counters: %v", v)
		}
	}
	if r.HistorySince.IsZero() || !r.HistorySince.Equal(epoch.Add(c.wall)) {
		t.Errorf("history since %v", r.HistorySince)
	}
}

func TestGapsStayGapsAndAMinuteIsTheMeanAndTheHighest(t *testing.T) {
	s, c := newStore(t, Options{})
	// 15 s samples with CPU rates 1, 2, 3, then nothing for two minutes, then 4.
	cpu := 0.0
	s.Add(k1, "g", c.reading(cpu, 0))
	for _, rate := range []float64{1, 2, 3} {
		c.tick(15 * time.Second)
		cpu += rate * 15
		s.Add(k1, "g", c.reading(cpu, 0))
	}
	c.tick(2 * time.Minute)
	c.tick(15 * time.Second)
	cpu += 4 * 15
	s.Add(k1, "g", c.reading(cpu, 0)) // across the break: no rate
	c.tick(15 * time.Second)
	cpu += 4 * 15
	s.Add(k1, "g", c.reading(cpu, 0))
	end := epoch.Add(c.wall)

	raw, _ := s.Query(k1, epoch, end, 15)
	v := series(t, raw, api.MetricCPUUsage, nil)
	var have []float64
	for _, x := range v {
		if x.Has() {
			have = append(have, float64(x))
		}
	}
	// The break was shorter than MaxStep, so the step across it is a rate: the
	// gap is in the slots, and only the slots there are no sample for are null.
	if len(have) < 4 {
		t.Fatalf("%v", v)
	}
	nulls := 0
	for _, x := range v {
		if !x.Has() {
			nulls++
		}
	}
	if nulls < 8 {
		t.Errorf("the two silent minutes were filled in: %v", v)
	}

	roll, _ := s.Query(k1, epoch, end, 60)
	cv := series(t, roll, api.MetricCPUUsage, nil)
	var mx []api.MetricValue
	for _, sr := range roll.Series {
		if sr.Name == api.MetricCPUUsage {
			mx = sr.Max
		}
	}
	if roll.StepSeconds != 60 || len(mx) != len(cv) {
		t.Fatalf("%d %d", roll.StepSeconds, len(mx))
	}
	// Minute 0 holds the rates 1, 2, 3 (slots 1, 2, 3): mean 2, highest 3.
	if !cv[0].Has() || math.Abs(float64(cv[0])-2) > 1e-6 || math.Abs(float64(mx[0])-3) > 1e-6 {
		t.Errorf("minute 0: mean %v max %v", cv[0], mx[0])
	}
}

func TestTheStepIsRoundedUpAndTheWindowIsBounded(t *testing.T) {
	s, c := newStore(t, Options{})
	s.Add(k1, "g", c.reading(1, 1))
	c.tick(15 * time.Second)
	s.Add(k1, "g", c.reading(2, 2))
	end := epoch.Add(c.wall)
	if r, err := s.Query(k1, end.Add(-time.Hour), end, 20); err != nil || r.StepSeconds != 30 {
		t.Errorf("%v %v", r.StepSeconds, err)
	}
	// More than an hour back: the minute is the step.
	if r, err := s.Query(k1, end.Add(-3*time.Hour), end, 15); err != nil || r.StepSeconds != 60 {
		t.Errorf("%v %v", r.StepSeconds, err)
	}
	// 24 hours at the minute: 1440 points, at most.
	if r, err := s.Query(k1, end.Add(-24*time.Hour), end, 60); err != nil || len(r.Times) > api.MetricsMaxPoints {
		t.Errorf("%d %v", len(r.Times), err)
	}
	// A window of an hour at 15 s is 240 points; of 6 hours at 15 s is made 60.
	if _, err := s.Query(k1, end.Add(-time.Hour), end, 1); err != nil {
		t.Errorf("%v", err)
	}
	// A machine nothing is kept of has an answer with no values.
	if r, err := s.Query(Key{"x", "y"}, end.Add(-time.Hour), end, 15); err != nil || len(r.Series) != 0 || len(r.Times) == 0 || !r.HistorySince.IsZero() {
		t.Errorf("%+v %v", r, err)
	}
	// A window before the oldest that is kept is cut to it.
	if r, _ := s.Query(k1, end.Add(-72*time.Hour), end, 60); r.Start.Before(end.Add(-24*time.Hour)) || len(r.Times) == 0 {
		t.Errorf("start %v", r.Start)
	}
}

func TestAFigureThatIsNotGivenHasAReasonAndNoSeries(t *testing.T) {
	s, c := newStore(t, Options{})
	for i := 0; i < 3; i++ {
		r := c.reading(float64(i), float64(i)*100)
		r.Missing = map[Figure]string{DiskRead: "Incus has no io controller", DiskWrite: "Incus has no io controller"}
		s.Add(k1, "g", r)
		c.tick(15 * time.Second)
	}
	r, _ := s.Query(k1, epoch, epoch.Add(c.wall), 15)
	for _, sr := range r.Series {
		if sr.Name == api.MetricDiskIO {
			t.Fatalf("a series of figures that are not given: %+v", sr)
		}
	}
	var got int
	for _, u := range r.Unavailable {
		if u.Name == api.MetricDiskIO && u.Reason != "" && u.Attributes["direction"] != "" {
			got++
		}
	}
	if got != 2 {
		t.Errorf("%+v", r.Unavailable)
	}
	l, ok := s.Latest(k1)
	if !ok || len(l.Unavailable) != 2 || !l.HaveAny {
		t.Errorf("%+v", l)
	}
	for _, v := range l.Values {
		if v.Name == api.MetricDiskIO {
			t.Errorf("a latest value of a figure that is not given: %+v", v)
		}
	}
}

func TestTheFiguresOfMachinesThatAreGoneAreDropped(t *testing.T) {
	s, c := newStore(t, Options{})
	for _, k := range []Key{{"e", "a"}, {"e", "b"}, {"f", "a"}} {
		s.Add(k, "g", c.reading(1, 1))
	}
	s.Retain(map[Key]bool{{"e", "a"}: true})
	if s.Len() != 1 {
		t.Fatalf("%d", s.Len())
	}
	s.Forget(Key{"e", "a"})
	if s.Len() != 0 {
		t.Fatal("not forgotten")
	}
}

func TestMemoryIsBoundedWhateverTheNumberOfMachinesAndReadings(t *testing.T) {
	s, c := newStore(t, Options{MaxMachines: 8})
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 3000; i++ {
		k := Key{"e", string(rune('a' + rng.Intn(40)))}
		c.tick(time.Duration(1+rng.Intn(20)) * time.Second)
		s.Add(k, "g", c.reading(float64(i), float64(i)*10))
		if s.Len() > 8 {
			t.Fatalf("%d machines are kept", s.Len())
		}
	}
	// What a machine holds is arrays of a fixed size: 24 hours and an hour.
	if got, max := Bytes(256), 64<<20; got > max {
		t.Errorf("256 machines may take %d bytes, more than %d", got, max)
	}
}

// The rates the store keeps are the ones a plain model computes: the counter's
// step over the monotonic time between two readings, when there was a reading
// before it, no counter started again, and the time is within MaxStep; a rate
// is never negative and never made across a break. A missed sample is not a
// break (the rate is the mean over the longer step), but its slot stays empty.
func TestPropertyRatesAreWhatAModelSaysAndNeverNegative(t *testing.T) {
	for seed := int64(0); seed < 300; seed++ {
		rng := rand.New(rand.NewSource(seed))
		s, c := newStore(t, Options{})
		model := map[int64]float64{} // slot -> rate, NaN for none
		cpu, prevCPU := 0.0, math.NaN()
		var prevAt time.Duration
		for i := 0; i < 100; i++ {
			dt := time.Duration(14000+rng.Intn(2000)) * time.Millisecond
			if rng.Intn(10) == 0 {
				dt = time.Duration(15+rng.Intn(60)) * time.Second // trouble: slower
			}
			c.tick(dt)
			if rng.Intn(12) == 0 {
				cpu = rng.Float64() * 5 // the counter started again
			} else {
				cpu += rng.Float64() * dt.Seconds() * 4
			}
			if rng.Intn(15) == 0 {
				continue // a missed sample
			}
			slot := slotOf(epoch.Add(c.wall))
			rate := math.NaN()
			if !math.IsNaN(prevCPU) {
				d := (c.wall - prevAt).Seconds()
				if cpu >= prevCPU && d > 0 && d <= 600 {
					rate = (cpu - prevCPU) / d
				}
			}
			model[slot] = rate
			prevCPU, prevAt = cpu, c.wall
			if !s.Add(k1, "g", c.reading(cpu, 0)) {
				t.Fatal("refused")
			}
		}
		end := epoch.Add(c.wall)
		res, err := s.Query(k1, end.Add(-55*time.Minute), end, 15)
		if err != nil {
			t.Fatal(err)
		}
		got := series(t, res, api.MetricCPUUsage, nil)
		for j, ts := range res.Times {
			slot := ts / 15
			want, in := model[slot]
			if !in {
				want = math.NaN()
			}
			g := float64(got[j])
			if !api.MetricValue(g).Has() {
				g = math.NaN()
			}
			if math.IsNaN(want) != math.IsNaN(g) || !math.IsNaN(want) && math.Abs(want-g) > 1e-4*(1+math.Abs(want)) {
				t.Fatalf("seed %d slot %d: have %v, the model says %v", seed, slot, g, want)
			}
			if !math.IsNaN(g) && g < 0 {
				t.Fatalf("seed %d: a negative rate %v", seed, g)
			}
		}
	}
}

// A coarser step is the mean and the highest of the finer values it covers, and
// a step with no value in it has none: for the steps made from the raw figures
// and for the minutes that are kept for a day.
func TestPropertyDownsamplingIsTheMeanAndTheHighestOfWhatItCovers(t *testing.T) {
	for seed := int64(0); seed < 100; seed++ {
		rng := rand.New(rand.NewSource(seed))
		s, c := newStore(t, Options{})
		raw := map[int64]float64{} // slot -> rate
		cpu, lastCPU, lastAt := 0.0, 0.0, time.Duration(0)
		s.Add(k1, "g", c.reading(cpu, 0))
		for i := 0; i < 200; i++ {
			c.tick(15 * time.Second)
			cpu += rng.Float64() * 3 * 15
			if rng.Intn(6) == 0 {
				continue // a missed sample: the next rate is over the longer step
			}
			s.Add(k1, "g", c.reading(cpu, 0))
			raw[slotOf(epoch.Add(c.wall))] = (cpu - lastCPU) / (c.wall - lastAt).Seconds()
			lastCPU, lastAt = cpu, c.wall
		}
		end := epoch.Add(c.wall)
		for _, step := range []int{15, 30, 45, 60, 120, 300} {
			res, err := s.Query(k1, epoch, end, step)
			if err != nil {
				t.Fatal(err)
			}
			var vals, maxs []api.MetricValue
			for _, sr := range res.Series {
				if sr.Name == api.MetricCPUUsage {
					vals, maxs = sr.Values, sr.Max
				}
			}
			st := int64(res.StepSeconds)
			if st < int64(step) || st%15 != 0 {
				t.Fatalf("step %d answered with %d", step, st)
			}
			for j, ts := range res.Times {
				var sum, mx float64
				n := 0
				for sl := ts / 15; sl*15 < ts+st; sl++ {
					if v, ok := raw[sl]; ok && sl > 0 {
						// the first slot has no rate; the model has only slots with one
						sum += v
						n++
						mx = math.Max(mx, v)
					}
				}
				g := api.NoMetric
				if vals != nil {
					g = vals[j]
				}
				if n == 0 {
					if g.Has() {
						t.Fatalf("seed %d step %d point %d: a value %v where nothing was", seed, step, j, g)
					}
					continue
				}
				if !g.Has() || math.Abs(float64(g)-sum/float64(n)) > 1e-3 {
					t.Fatalf("seed %d step %d point %d: mean %v, want %v", seed, step, j, g, sum/float64(n))
				}
				if res.StepSeconds > 15 && math.Abs(float64(maxs[j])-mx) > 1e-3 {
					t.Fatalf("seed %d step %d point %d: max %v, want %v", seed, step, j, maxs[j], mx)
				}
			}
		}
	}
}

func TestAfterADayTheOldFiguresAreGoneAndTheRingsHoldThePresent(t *testing.T) {
	s, c := newStore(t, Options{})
	cpu := 0.0
	for i := 0; i < 26*240; i++ { // 26 hours at 15 s
		s.Add(k1, "g", c.reading(cpu, 0))
		c.tick(15 * time.Second)
		cpu += 0.5 * 15 // half a processor
	}
	end := epoch.Add(c.wall)
	res, err := s.Query(k1, end.Add(-24*time.Hour), end, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Times) != api.MetricsMaxPoints && len(res.Times) != api.MetricsMaxPoints-1 {
		t.Errorf("%d points", len(res.Times))
	}
	cpuS := series(t, res, api.MetricCPUUsage, nil)
	for i, v := range cpuS {
		if i == len(cpuS)-1 {
			break // the minute that has not begun
		}
		if !v.Has() || math.Abs(float64(v)-0.5) > 1e-4 {
			t.Fatalf("point %d: %v", i, v)
		}
	}
	// The hour, at 15 s.
	hour, err := s.Query(k1, end.Add(-time.Hour), end, 0)
	if err != nil || hour.StepSeconds != 15 {
		t.Fatalf("%d %v", hour.StepSeconds, err)
	}
	for i, v := range series(t, hour, api.MetricCPUUsage, nil) {
		if i < len(hour.Times)-1 && (!v.Has() || math.Abs(float64(v)-0.5) > 1e-4) {
			t.Fatalf("raw point %d: %v", i, v)
		}
	}
	// Nothing older than a day is in the answer to a question about it.
	old, err := s.Query(k1, end.Add(-26*time.Hour), end.Add(-25*time.Hour), 60)
	if err == nil {
		for _, v := range series(t, old, api.MetricCPUUsage, nil) {
			if v.Has() {
				t.Fatal("a value from 25 hours ago")
			}
		}
	}
}

// A reading is in the slot it falls in, not the nearest one: the newest reading
// must be in an answer that ends at that moment, wherever in its 15 seconds it
// is (found when a sampler test failed one run in three, by the second it
// began at).
func TestTheNewestReadingIsInAnAnswerThatEndsNow(t *testing.T) {
	for off := time.Duration(0); off < 15*time.Second; off += time.Second {
		s, c := newStore(t, Options{})
		c.tick(off)
		s.Add(k1, "g", c.reading(0, 0))
		c.tick(15 * time.Second)
		s.Add(k1, "g", c.reading(15, 15*100))
		r, err := s.Query(k1, epoch, epoch.Add(c.wall), 15)
		if err != nil {
			t.Fatal(err)
		}
		if got := lastValue(series(t, r, api.MetricCPUUsage, nil)); got != 1 {
			t.Errorf("offset %v: the newest rate is not in the answer: %v", off, got)
		}
		if l, ok := s.Latest(k1); !ok || l.At.Sub(epoch.Add(c.wall)) != 0 {
			t.Errorf("offset %v: latest %+v %v", off, l, ok)
		}
	}
}

// What guests say of themselves must never make an answer that is not JSON
// (encoding/json refuses Inf and NaN) or a number a chart can't use.
func TestAnswersAreAlwaysValidJSONWhateverTheReadingsSay(t *testing.T) {
	hostile := []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1, 0, 1, 1e18, 1e300, math.MaxFloat64, -math.MaxFloat64, 5e-324, 1 << 60, 1<<60 + 1e5}
	for seed := int64(0); seed < 200; seed++ {
		rng := rand.New(rand.NewSource(seed))
		s, c := newStore(t, Options{})
		pick := func() float64 {
			if rng.Intn(3) == 0 {
				return hostile[rng.Intn(len(hostile))]
			}
			return rng.Float64() * 1e9
		}
		for i := 0; i < 120; i++ {
			c.tick(time.Duration(1+rng.Intn(20)) * time.Second)
			r := c.reading(pick(), pick())
			r.MemUsed, r.MemCached, r.MemLimit = pick(), pick(), pick()
			r.CPULimit, r.FSUsed, r.FSLimit = pick(), pick(), pick()
			r.DiskRead, r.DiskWritten = pick(), pick()
			r.NetRx, r.NetTx = pick(), pick()
			s.Add(k1, "g", r)
		}
		for _, step := range []int{0, 15, 60, 300, 3600} {
			res, err := s.Query(k1, epoch.Add(c.wall-3*time.Hour), epoch.Add(c.wall), step)
			if err != nil {
				t.Fatal(err)
			}
			m := api.MachineMetrics{Machine: "m", Start: res.Start, End: res.End, StepSeconds: res.StepSeconds,
				Times: res.Times, Series: res.Series, Unavailable: res.Unavailable, Restarts: res.Restarts}
			b, err := json.Marshal(m)
			if err != nil || !json.Valid(b) {
				t.Fatalf("seed %d step %d: %v", seed, step, err)
			}
			var back api.MachineMetrics
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			for _, sr := range back.Series {
				for _, v := range append(append([]api.MetricValue{}, sr.Values...), sr.Max...) {
					if v.Has() && (v < 0 || v > maxFigure) {
						t.Fatalf("seed %d: %s has %v", seed, sr.Name, float64(v))
					}
				}
			}
		}
		l, _ := s.Latest(k1)
		b, err := json.Marshal(api.MachineLatest{Machine: "m", Values: l.Values, Unavailable: l.Unavailable})
		if err != nil || !json.Valid(b) {
			t.Fatalf("seed %d latest: %v", seed, err)
		}
		for _, v := range l.Values {
			if v.Value.Has() && (v.Value < 0 || v.Value > maxFigure) {
				t.Fatalf("seed %d: %s latest %v", seed, v.Name, float64(v.Value))
			}
		}
	}
}

// A machine that has just come up has figures in the minute it is in only, and that minute is not over: the day by the
// minute has it, as its last point, whatever second of the minute it is, and asking from a time inside it gives it again.
func TestTheMinuteThatIsNotOverIsInTheDayBytheMinute(t *testing.T) {
	for off := time.Duration(0); off < time.Minute; off += time.Second {
		s, c := newStore(t, Options{})
		c.tick(off)
		s.Add(k1, "g", c.reading(0, 0))
		c.tick(15 * time.Second)
		s.Add(k1, "g", c.reading(15, 15*100))
		now := epoch.Add(c.wall)
		r, err := s.Query(k1, now.Add(-24*time.Hour+2*time.Minute), time.Time{}, 60)
		if err != nil {
			t.Fatal(err)
		}
		if got := lastValue(series(t, r, api.MetricCPUUsage, nil)); got != 1 {
			t.Errorf("offset %v: the minute that is not over has no processor figure: %v (times %v)", off, got, r.Times[len(r.Times)-2:])
		}
		if got := lastValue(series(t, r, api.MetricMemoryUsage, nil)); math.IsNaN(got) {
			t.Errorf("offset %v: the minute that is not over has no memory figure", off)
		}
		// the next request of the page asks from the last step it has: that minute again, with what came since
		c.tick(15 * time.Second)
		s.Add(k1, "g", c.reading(30, 30*100))
		r2, err := s.Query(k1, time.Unix(r.Times[len(r.Times)-1], 0), time.Time{}, 60)
		if err != nil {
			t.Fatal(err)
		}
		if r2.Times[0] != r.Times[len(r.Times)-1] {
			t.Errorf("offset %v: asking from the last step gives %v, not that step %v", off, r2.Times, r.Times[len(r.Times)-1])
		}
	}
}
