package vagrantfile

import (
	"context"
	"testing"
)

// `usb` of the provider block: the ids of a host device, as a wish. What is wrong is refused naming the setting.
func TestUSBOfTheProviderBlock(t *testing.T) {
	skipNoEngine(t)
	load := func(body string) *Config {
		vf := writeVF(t, "Vagrant.configure('2') do |c|\n  c.vm.box = 'x'\n  c.vm.provider :incus do |i|\n"+body+"\n  end\nend\n")
		cfg, err := Load(context.Background(), Options{Path: vf, Interpreter: "builtin-only"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load("    i.usb vendor: \"0557\", product: \"2221\"\n    i.usb vendor: \"0A5C\", product: \"21e8\", serial: \"AB 12\"\n    i.usb vendor: 0x0403, product: 0x6001")
	if len(cfg.Problems) != 0 {
		t.Fatalf("%+v", cfg.Problems)
	}
	u := cfg.Machines[0].USB
	if len(u) != 3 || u[0].VendorID != "0557" || u[0].ProductID != "2221" || u[0].Serial != "" ||
		u[1].VendorID != "0a5c" || u[1].ProductID != "21e8" || u[1].Serial != "AB 12" ||
		u[2].VendorID != "0403" || u[2].ProductID != "6001" || u[0].Line == 0 {
		t.Errorf("%+v", u)
	}
	for body, setting := range map[string]string{
		`i.usb`:                 "config.vm.provider incus usb",
		`i.usb "0557:2221"`:     "config.vm.provider incus usb",
		`i.usb vendor: "0557"`:  "config.vm.provider incus usb product",
		`i.usb product: "2221"`: "config.vm.provider incus usb vendor",
		`i.usb vendor: "0557", product: "2221", bus: 1`: "config.vm.provider incus usb bus",
		`i.usb vendor: ["0557"], product: "2221"`:       "config.vm.provider incus usb vendor",
	} {
		cfg := load(body)
		if len(cfg.Problems) == 0 || cfg.Problems[0].Setting != setting {
			t.Errorf("%s: %+v", body, cfg.Problems)
		}
	}
}
