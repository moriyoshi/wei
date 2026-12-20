//go:build egress_test

package main

import (
	"net"
	"net/http"
	httppprof "net/http/pprof"
	"os"
)

// The daemon of the end-to-end tests can serve Go's profiles (CPU, heap, goroutines) on a loopback address, for finding what an idle daemon
// spends its time on (JOURNAL.md, 2026-12-30). It is off unless WEI_PPROF_ADDR names a loopback host:port. The daemon that ships has none of
// this: scripts/check-release.sh looks for the variable's name in it.
func init() {
	addr := os.Getenv("WEI_PPROF_ADDR")
	if addr == "" {
		return
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" || !net.ParseIP(host).IsLoopback() {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", httppprof.Index)
	mux.HandleFunc("/debug/pprof/profile", httppprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", httppprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", httppprof.Trace)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return
	}
	go func() { _ = http.Serve(l, mux) }()
}
