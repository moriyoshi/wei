package incusengine

import (
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/machine"
)

func TestWindowsEvaluationLicenseIsShownWithDaysLeft(t *testing.T) {
	r := newRig(t)
	end := time.Now().Add(40*24*time.Hour + time.Hour)
	r.world.SetWindowsLicense(machine.InstanceName("shop", "win"), "ServerStandardEval", &end)
	upWin(r)
	l := r.machine("shop", "win").WindowsLicense
	if l == nil || l.Edition != "ServerStandardEval" || !l.Evaluation || !l.Server || l.Expired || l.DaysLeft == nil || *l.DaysLeft != 40 || l.ExpiresAt == nil {
		t.Fatalf("%+v", l)
	}
}

func TestWindowsEvaluationThatEndedIsExpired(t *testing.T) {
	r := newRig(t)
	end := time.Now().Add(-48 * time.Hour)
	r.world.SetWindowsLicense(machine.InstanceName("shop", "win"), "ServerDatacenterEval", &end)
	upWin(r)
	l := r.machine("shop", "win").WindowsLicense
	if l == nil || !l.Expired || l.DaysLeft == nil || *l.DaysLeft != 0 {
		t.Fatalf("%+v", l)
	}
}

func TestWindowsLicensedAndUnsaidAreNotEvaluations(t *testing.T) {
	r := newRig(t)
	r.world.SetWindowsLicense(machine.InstanceName("shop", "win"), "ServerStandard", nil)
	upWin(r)
	l := r.machine("shop", "win").WindowsLicense
	if l == nil || l.Evaluation || l.ExpiresAt != nil {
		t.Fatalf("%+v", l)
	}
	r2 := newRig(t)
	upWin(r2)
	if l := r2.machine("shop", "win").WindowsLicense; l != nil {
		t.Fatalf("an agent that says nothing gave %+v", l)
	}
}
