package narrow

import "github.com/moriyoshi/wei/internal/narrow/devicelabel"

// The rules of the label are in internal/narrow/devicelabel, which the CLI links without the rest of this package (and so without
// the engine).

// MaxLabel is the longest DNS label (RFC 1035, 1123).
const MaxLabel = devicelabel.MaxLabel

// DeviceLabel is the label that is asked for, without a hash when the two names fit.
func DeviceLabel(env, machine string) string { return devicelabel.DeviceLabel(env, machine) }

// DeviceLabelHashed is the label with the hash, for a machine whose plain label is taken (devicelabel.DeviceLabelHashed).
func DeviceLabelHashed(env, machine string, n ...int) string {
	return devicelabel.DeviceLabelHashed(env, machine, n...)
}
