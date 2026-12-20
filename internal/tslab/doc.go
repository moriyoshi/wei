// Package tslab is the trial's test bench for the machine's membership of a
// tailnet: Tailscale's own test control server, DERP and STUN on 127.0.0.1, tsnet
// nodes (the member with a vtun.Device as its TUN, and plain peers), and a
// machine's network stack in the test process (gVisor) behind the frames of
// package netframe. Everything is in _test.go files; this file only names the
// package.
package tslab
