package screenwatch

// A measurement, not a test: it runs only with WATCH_MEASURE=1 and prints a
// table.
//
//	WATCH_MEASURE=1 go test -run TestMeasure -v -timeout 30m ./internal/screenwatch
//
// The server side (hub, one SPICE server per watcher, a synthetic 1920x1080
// feed that stands for the AI client's viewer) runs in this process, whose CPU
// is read from getrusage. The viewers (the page's own client, scrclient) run
// in a child process, so that their cost isn't counted, and say how long a
// change took from the feed to their picture: the feed stamps the time (ms) into
// the first pixel of every update.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

const (
	mW, mH = 1920, 1080
)

// synthFeed is a 1920x1080 picture that the workloads change.
type synthFeed struct {
	mu  sync.Mutex
	pix []byte // RGBA
}

func (f *synthFeed) Size() (int, int) { return mW, mH }
func (f *synthFeed) CopyRect(dst []byte, x, y, w, h int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for r := 0; r < h; r++ {
		copy(dst[r*w*4:(r+1)*w*4], f.pix[((y+r)*mW+x)*4:((y+r)*mW+x+w)*4])
	}
	return w * h * 4
}

// fill writes text-like content (mostly background, with runs of dark pixels)
// into a rectangle and returns it.
func (f *synthFeed) fill(rng *rand.Rand, x, y, w, h int, noise bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for r := 0; r < h; r++ {
		row := f.pix[((y+r)*mW+x)*4:]
		for c := 0; c < w; {
			run := 1 + rng.Intn(6)
			var v [3]byte
			if noise {
				v = [3]byte{byte(rng.Intn(256)), byte(rng.Intn(256)), byte(rng.Intn(256))}
			} else if rng.Intn(3) == 0 {
				v = [3]byte{30, 30, 30}
			} else {
				v = [3]byte{245, 245, 245}
			}
			for k := 0; k < run && c < w; k, c = k+1, c+1 {
				row[c*4], row[c*4+1], row[c*4+2], row[c*4+3] = v[0], v[1], v[2], 255
			}
		}
	}
}

func (f *synthFeed) stamp(ms int64) {
	f.mu.Lock()
	v := uint32(ms) & 0xffffff
	f.pix[0], f.pix[1], f.pix[2], f.pix[3] = byte(v>>16), byte(v>>8), byte(v), 255
	f.mu.Unlock()
}

type workload struct {
	name string
	run  func(f *synthFeed, h *Hub, rng *rand.Rand, epoch time.Time, stop <-chan struct{})
}

func every(hz int, stop <-chan struct{}, f func(i int)) {
	t := time.NewTicker(time.Second / time.Duration(hz))
	defer t.Stop()
	for i := 0; ; i++ {
		select {
		case <-stop:
			return
		case <-t.C:
			f(i)
		}
	}
}

func update(f *synthFeed, h *Hub, epoch time.Time, rects ...[4]int) {
	f.stamp(time.Since(epoch).Milliseconds())
	h.Damage(0, 0, 1, 1)
	for _, r := range rects {
		h.Damage(r[0], r[1], r[2], r[3])
	}
}

var workloads = []workload{
	{"typing 10 Hz, 16x20 px", func(f *synthFeed, h *Hub, rng *rand.Rand, epoch time.Time, stop <-chan struct{}) {
		every(10, stop, func(i int) {
			x, y := 100+(i%80)*16, 400
			f.fill(rng, x, y, 16, 20, false)
			update(f, h, epoch, [4]int{x, y, 16, 20})
		})
	}},
	{"scrolling 30 Hz, 1920x900 px", func(f *synthFeed, h *Hub, rng *rand.Rand, epoch time.Time, stop <-chan struct{}) {
		every(30, stop, func(i int) {
			f.fill(rng, 0, 100, mW, 900, false)
			update(f, h, epoch, [4]int{0, 100, mW, 900})
		})
	}},
	{"video-like 30 Hz, 640x360 px", func(f *synthFeed, h *Hub, rng *rand.Rand, epoch time.Time, stop <-chan struct{}) {
		every(30, stop, func(i int) {
			f.fill(rng, 640, 360, 640, 360, true)
			update(f, h, epoch, [4]int{640, 360, 640, 360})
		})
	}},
	{"full-screen video 30 Hz (worst)", func(f *synthFeed, h *Hub, rng *rand.Rand, epoch time.Time, stop <-chan struct{}) {
		every(30, stop, func(i int) {
			f.fill(rng, 0, 0, mW, mH, true)
			update(f, h, epoch, [4]int{0, 0, mW, mH})
		})
	}},
}

func cpu() time.Duration {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

type viewerReport struct {
	Updates int       `json:"updates"`
	DelayMs []float64 `json:"delay_ms"`
}

func TestMeasure(t *testing.T) {
	if os.Getenv("WATCH_MEASURE") == "" {
		t.Skip("set WATCH_MEASURE=1")
	}
	secs := 8
	if v, err := strconv.Atoi(os.Getenv("WATCH_SECONDS")); err == nil {
		secs = v
	}
	fmt.Printf("\n%-34s %8s %10s %12s %10s %10s %10s\n", "workload", "watchers", "CPU (net)", "CPU/watcher", "delay p50", "p95", "max")
	for _, wl := range workloads {
		if o := os.Getenv("WATCH_ONLY"); o != "" && !strings.Contains(wl.name, o) {
			continue
		}
		base := 0.0 // what making the changes costs in this process, with no watcher
		for _, n := range []int{0, 1, 3, 8} {
			if os.Getenv("WATCH_N") != "" && strconv.Itoa(n) != os.Getenv("WATCH_N") && n != 0 {
				continue
			}
			cpuS, rep := measureOne(t, wl, n, time.Duration(secs)*time.Second)
			if n == 0 {
				base = cpuS
				continue
			}
			cpuS -= base
			var all []float64
			for _, r := range rep {
				// The first is the picture before the workload began.
				for _, d := range r.DelayMs[min(1, len(r.DelayMs)):] {
					if d < 60000 {
						all = append(all, d)
					}
				}
			}
			sort.Float64s(all)
			pick := func(p float64) string {
				if len(all) == 0 {
					return "-"
				}
				return fmt.Sprintf("%.0f ms", all[int(float64(len(all)-1)*p)])
			}
			per := fmt.Sprintf("%.1f%%", cpuS*100/float64(n))
			fmt.Printf("%-34s %8d %9.1f%% %12s %10s %10s %10s\n", wl.name, n, cpuS*100, per, pick(0.5), pick(0.95), pick(1))
		}
	}
}

func measureOne(t *testing.T, wl workload, n int, d time.Duration) (cores float64, reps []viewerReport) {
	f := &synthFeed{pix: make([]byte, mW*mH*4)}
	rng := rand.New(rand.NewSource(1))
	f.fill(rng, 0, 0, mW, mH, false)
	pr, _ := strconv.Atoi(os.Getenv("WATCH_PIXELRATE")) // 0: the default
	hub := NewHub(f, Options{PixelRate: pr})
	defer hub.End(0, "done")
	epoch := time.Now().Add(-time.Second)

	finish := startViewers(t, hub, n, epoch)
	time.Sleep(500 * time.Millisecond) // the first pictures are sent
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { wl.run(f, hub, rng, epoch, stop); close(done) }()
	c0, w0 := cpu(), time.Now()
	time.Sleep(d)
	c1, w1 := cpu(), time.Now()
	close(stop)
	<-done
	cores = float64(c1-c0) / float64(w1.Sub(w0))
	reps = finish()
	return cores, reps
}

// TestMeasureViewers is the child of TestMeasure: n viewers, as the page's.
func TestMeasureViewers(t *testing.T) {
	addrs := os.Getenv("WATCH_VIEWERS")
	if addrs == "" {
		t.Skip("child of TestMeasure")
	}
	ns, _ := strconv.ParseInt(os.Getenv("WATCH_EPOCH"), 10, 64)
	epoch := time.Unix(0, ns)
	var mu sync.Mutex
	var reps []*viewerReport
	var ready atomic.Int32
	var clients []*client.Client
	list := strings.Split(addrs, ",")
	for _, a := range list {
		rep := &viewerReport{}
		reps = append(reps, rep)
		var cl *client.Client
		poke := make(chan struct{}, 1)
		cl = client.New(client.Options{
			Dial: func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
				return net.Dial("tcp", a)
			},
			// Called with the client's lock held: only a signal.
			OnDamageRect: func(x, y, w, h int) {
				select {
				case poke <- struct{}{}:
				default:
				}
			},
		})
		go func() {
			var last int64 = -1
			var px [4]byte
			for range poke {
				if cl.CopyRect(px[:], 0, 0, 1, 1) == 0 {
					continue
				}
				stamp := int64(px[0])<<16 | int64(px[1])<<8 | int64(px[2])
				if stamp == last {
					continue
				}
				last = stamp
				now := time.Since(epoch).Milliseconds() & 0xffffff
				mu.Lock()
				rep.Updates++
				rep.DelayMs = append(rep.DelayMs, float64((now-stamp)&0xffffff))
				mu.Unlock()
			}
		}()
		clients = append(clients, cl)
		if err := cl.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		ready.Add(1)
	}
	for _, cl := range clients {
		for {
			if w, _ := cl.Size(); w > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	fmt.Println("READY")
	io.Copy(io.Discard, os.Stdin)
	mu.Lock()
	b, _ := json.Marshal(reps)
	mu.Unlock()
	fmt.Println("REPORT " + string(b))
}

// startViewers connects n watchers of the hub, whose viewers (the page's
// client) run in a child process; finish ends them and returns what they saw.
func startViewers(t testing.TB, hub *Hub, n int, epoch time.Time) (finish func() []viewerReport) {
	var ports []string
	ctx, cancel := context.WithCancel(context.Background())
	var lns []net.Listener
	for i := 0; i < n; i++ {
		w, err := hub.NewWatch()
		if err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, l)
		ports = append(ports, l.Addr().String())
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go w.Channel(ctx, c)
			}
		}()
	}
	closeAll := func() {
		cancel()
		for _, l := range lns {
			l.Close()
		}
	}
	if n == 0 {
		return func() []viewerReport { closeAll(); return nil }
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestMeasureViewers", "-test.v")
	cmd.Env = append(os.Environ(), "WATCH_VIEWERS="+strings.Join(ports, ","), "WATCH_EPOCH="+strconv.FormatInt(epoch.UnixNano(), 10))
	stdin, _ := cmd.StdinPipe()
	so, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	out := bufio.NewReader(so)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for {
		line, err := out.ReadString('\n')
		if err != nil {
			t.Fatalf("viewers: %v", err)
		}
		if strings.HasPrefix(line, "READY") {
			break
		}
	}
	return func() []viewerReport {
		stdin.Close()
		var reps []viewerReport
		for {
			line, err := out.ReadString('\n')
			if err != nil {
				break
			}
			if strings.HasPrefix(line, "REPORT ") {
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "REPORT ")), &reps); err != nil {
					t.Fatal(err)
				}
			}
		}
		cmd.Wait()
		closeAll()
		return reps
	}
}

// TestMeasureClientImpact asks whether watchers slow the AI client's own
// calls: a real client viewer of a guest that shows full-screen noise 30 times
// a second (the worst case above), with 0, 1, 3 and 8 watchers. The calls are
// a screenshot (a copy of the whole picture, which is what the viewer's lock
// is held for) and a key press, timed to the moment the guest has it.
func TestMeasureClientImpact(t *testing.T) {
	if os.Getenv("WATCH_MEASURE") == "" {
		t.Skip("set WATCH_MEASURE=1")
	}
	fmt.Printf("\n%-9s %-22s %-22s %-22s\n", "watchers", "screenshot p50/p95/max", "key to guest p50/p95/max", "picture frames at the client")
	for _, n := range []int{0, 1, 3, 8} {
		g := newSpyGuest(mW, mH)
		ai := connectAI(t, g, Options{})
		finish := startViewers(t, ai.hub, n, time.Now())
		stop := make(chan struct{})
		var frames atomic.Int64
		done := make(chan struct{})
		go func() { // the guest: noise over the whole screen, 30 times a second
			defer close(done)
			rng := rand.New(rand.NewSource(2))
			full := rect(0, 0, mW, mH)
			every(30, stop, func(int) {
				g.mu.Lock()
				for i := range g.frame.Pix {
					g.frame.Pix[i] = rng.Uint32() & 0xffffff
				}
				sink, f := g.sink, g.frame
				g.mu.Unlock()
				if sink != nil {
					sink.Present(f, []compositor.Rect{full})
				}
				frames.Add(1)
			})
		}()
		time.Sleep(time.Second)
		var shots, keys []float64
		buf := make([]byte, mW*mH*4)
		end := time.Now().Add(10 * time.Second)
		for time.Now().Before(end) {
			t0 := time.Now()
			ai.CopyRect(buf, 0, 0, mW, mH)
			shots = append(shots, float64(time.Since(t0).Microseconds())/1000)
			before := g.count("Key")
			t0 = time.Now()
			ai.Key("KeyA", true)
			ai.Key("KeyA", false)
			for g.count("Key") < before+2 && time.Since(t0) < 5*time.Second {
				time.Sleep(200 * time.Microsecond)
			}
			keys = append(keys, float64(time.Since(t0).Microseconds())/1000)
			time.Sleep(100 * time.Millisecond)
		}
		close(stop)
		<-done
		finish()
		pct := func(v []float64) string {
			sort.Float64s(v)
			return fmt.Sprintf("%.2f / %.2f / %.2f ms", v[len(v)/2], v[len(v)*95/100], v[len(v)-1])
		}
		fmt.Printf("%-9d %-22s %-22s %d\n", n, pct(shots), pct(keys), frames.Load())
	}
}
