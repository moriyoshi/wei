//go:build race

package vt

// The race detector makes the emulator several times slower; a limit on time
// is for the speed of the code, not of the detector.
const raceSlowdown = 6
