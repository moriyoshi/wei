package usbredir

import (
	"bytes"
	"testing"
)

func TestRewriteConfigHidesInterfaces(t *testing.T) {
	_, cfg := CompositeDescriptors()
	only1 := func(i uint8) bool { return i == 1 }
	out, err := RewriteConfig(cfg, only1)
	if err != nil {
		t.Fatal(err)
	}
	if out[4] != 1 || int(out[2])|int(out[3])<<8 != len(out) || len(out) >= len(cfg) {
		t.Fatalf("header: bNumInterfaces %d wTotalLength %d of %d bytes (was %d)", out[4], int(out[2])|int(out[3])<<8, len(out), len(cfg))
	}
	// No hid descriptor (0x21), no interface association, no storage endpoint.
	for _, b := range [][]byte{{9, 0x21}, {8, descIAD}, {7, descEndpoint, 0x83}, {7, descEndpoint, 0x04}} {
		if bytes.Contains(out, b) {
			t.Errorf("% x is still there", b)
		}
	}
	_, ifs, err := ParseConfig(out)
	if err != nil || len(ifs) != 1 || ifs[0].Number != 1 || len(ifs[0].Alts[0].Endpoints) != 3 {
		t.Fatalf("%+v %v", ifs, err)
	}
	if err := CheckConfig(out, only1); err != nil {
		t.Fatal(err)
	}
	// Everything granted: nothing changes but the bytes are the same.
	all, _ := RewriteConfig(cfg, func(uint8) bool { return true })
	if !bytes.Equal(all, cfg) {
		t.Fatal("a rewrite that hides nothing changed the descriptor")
	}
	// Nothing granted: the header alone.
	none, _ := RewriteConfig(cfg, func(uint8) bool { return false })
	if len(none) != 9 || none[4] != 0 {
		t.Fatalf("% x", none)
	}
}

// An interface association descriptor that groups interfaces some of which are hidden goes with them: the group no longer exists.
func TestRewriteDropsAnAssociationWithAHiddenMember(t *testing.T) {
	cfg := ConfigDescriptor(1,
		InterfaceAssociation(0, 2, 2, 2, 1),
		InterfaceDescriptor(0, 0, 2, 2, 1, []byte{5, 0x24, 0, 0x10, 1}),
		InterfaceDescriptor(1, 0, 10, 0, 0, nil, [4]uint16{0x01, 2, 512, 0}, [4]uint16{0x81, 2, 512, 0}),
		InterfaceAssociation(2, 1, 0xff, 0, 0),
		InterfaceDescriptor(2, 0, 0xff, 0, 0, nil, [4]uint16{0x02, 2, 512, 0}))
	both := func(i uint8) bool { return i != 1 }
	out, err := RewriteConfig(cfg, both)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte{8, descIAD, 0, 2}) {
		t.Fatal("the association of interfaces 0 and 1 stayed with 1 gone")
	}
	if !bytes.Contains(out, []byte{8, descIAD, 2, 1}) || out[4] != 2 {
		t.Fatalf("the association of interface 2 went: % x", out)
	}
	// The class-specific descriptor of interface 0 goes with it when 0 is hidden.
	out, _ = RewriteConfig(cfg, func(i uint8) bool { return i == 2 })
	if bytes.Contains(out, []byte{5, 0x24}) {
		t.Fatal("a class-specific descriptor of a hidden interface stayed")
	}
}

func TestRewriteRefusesWhatIsNotADescriptor(t *testing.T) {
	_, cfg := VendorEchoDescriptors()
	keep := func(uint8) bool { return true }
	bad := map[string][]byte{
		"short":                  cfg[:8],
		"not a configuration":    append([]byte{9, 1}, cfg[2:]...),
		"total beyond the bytes": append(append([]byte(nil), cfg[:2]...), append([]byte{0xff, 0x00}, cfg[4:]...)...),
		"a descriptor of 1 byte": append(append([]byte(nil), cfg[:9]...), 1, 4),
		"a descriptor past the end": func() []byte {
			b := append([]byte(nil), cfg...)
			b[9] = 200
			return b
		}(),
	}
	for name, b := range bad {
		if _, err := RewriteConfig(b, keep); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckConfig(t *testing.T) {
	_, cfg := CompositeDescriptors()
	allowed := func(i uint8) bool { return i == 1 }
	if err := CheckConfig(cfg, allowed); err == nil {
		t.Fatal("a configuration with the hid interface passed")
	}
	re, _ := RewriteConfig(cfg, allowed)
	// Every cut of the right descriptor passes (the guest reads nine bytes, then everything).
	for n := 0; n <= len(re); n++ {
		if err := CheckConfig(re[:n], allowed); err != nil {
			t.Fatalf("the first %d bytes: %v", n, err)
		}
	}
	// Bytes beyond the length it says, and a count that is wrong.
	if err := CheckConfig(append(append([]byte(nil), re...), 0), allowed); err == nil {
		t.Fatal("bytes beyond wTotalLength")
	}
	wrong := append([]byte(nil), re...)
	wrong[4] = 2
	if err := CheckConfig(wrong, allowed); err == nil {
		t.Fatal("a wrong bNumInterfaces")
	}
}
