// Command serve runs a scripted SPICE server behind the daemon's channel URL
// shape, and serves a directory of static files next to it, for the browser
// tests of web/src/screen. It is test support, not part of the product.
//
//	serve -listen 127.0.0.1:8480 -static web/.screen-test -ticket T1
//
// The page is given the Content-Security-Policy the product sets for it, so a
// CSP violation shows up in the tests.
package main

import (
	"flag"
	"image"
	_ "image/png"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/moriyoshi/wei/internal/screen/scriptspice"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8480", "address")
	static := flag.String("static", "", "directory of static files to serve at /")
	ticket := flag.String("ticket", "T1", "the ticket the channel URL needs")
	password := flag.String("password", "", "SPICE password the client must send")
	noAgent := flag.Bool("no-agent", false, "no guest agent")
	noResize := flag.Bool("no-resize", false, "the guest agent can't resize")
	ignoreResize := flag.Bool("ignore-resize", false, "the guest agent takes a resize request and keeps its size")
	hostResizes := flag.Bool("host-resizes", false, "a virtio-gpu machine: the device takes the monitors config, the agent does not get it")
	resizeHint := flag.Bool("resize-hint", false, "the guest agent applies the private resize hint")
	agentMouse := flag.Bool("agent-mouse", false, "the pointer goes to the guest agent, as spice-server does when an agent has the channel")
	noClip := flag.Bool("no-clipboard", false, "the guest agent has no clipboard")
	announceDelay := flag.Duration("announce-delay", 0, "the guest agent says what it can do this long after it connected")
	textInput := flag.Bool("text-input", false, "the guest agent supports text input")
	textDelay := flag.Duration("text-delay", 0, "the agent channel is this slow with text (shows that keys and text keep their order)")
	relative := flag.Bool("relative-only", false, "no absolute pointer")
	lz4 := flag.Bool("lz4", false, "send LZ4 pictures")
	quic := flag.Bool("quic", false, "send every picture in QUIC, which the viewer can't decode (it should say so)")
	inputsDelay := flag.Duration("inputs-delay", 0, "the inputs channel links this late, after the display is up")
	picture := flag.String("picture", "", "a PNG file to draw instead of the coloured quarters (for the pictures of the manuals)")
	forward := flag.String("spice", "", "forward the channel URL to a real SPICE server, network:address (tcp:127.0.0.1:5931, unix:/run/q.spice) instead of scripting one")
	audio := flag.Bool("audio", false, "the machine has a sound device (a playback channel)")
	verbose := flag.Bool("v", false, "log events")
	w := flag.Int("w", 1024, "width")
	h := flag.Int("h", 768, "height")
	flag.Parse()
	opt := scriptspice.Options{Width: *w, Height: *h, Password: *password, NoAgent: *noAgent, NoResize: *noResize, NoClipboard: *noClip, IgnoreResize: *ignoreResize, HostResizes: *hostResizes, AgentMouse: *agentMouse, ResizeHint: *resizeHint,
		TextInput: *textInput, TextDelay: *textDelay, RelativeOnly: *relative, LZ4: *lz4, Quic: *quic, InputsDelay: *inputsDelay, AnnounceDelay: *announceDelay, Audio: *audio}
	if *picture != "" {
		f, err := os.Open(*picture)
		if err != nil {
			log.Fatal(err)
		}
		img, _, err := image.Decode(f)
		f.Close()
		if err != nil {
			log.Fatalf("%s: %v", *picture, err)
		}
		opt.Picture = img
	}
	if *verbose {
		opt.Logf = log.Printf
	}
	s, err := scriptspice.New(opt)
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	api := s.Handler(scriptspice.WSOptions{Ticket: *ticket})
	if *forward != "" {
		network, addr, ok := strings.Cut(*forward, ":")
		if !ok {
			log.Fatal("-spice wants network:address")
		}
		api = scriptspice.Forward(network, addr, *ticket)
	}
	mux.Handle("/screens/", api)
	mux.Handle("/ctl/", api)
	if *static != "" {
		fs := http.FileServer(http.Dir(*static))
		mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// what the product sends for the page: nothing beyond the page's own files, wasm allowed, workers from the same origin
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; connect-src 'self' ws://"+r.Host+"; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'none'")
			w.Header().Set("Cache-Control", "no-store")
			fs.ServeHTTP(w, r)
		}))
	}
	log.Printf("listening on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, mux))
}
