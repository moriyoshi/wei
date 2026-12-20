//go:build windows

package guest

import (
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/moriyoshi/wei/internal/agent/api"
)

var (
	slc                    = windows.NewLazySystemDLL("slc.dll")
	procSLOpen             = slc.NewProc("SLOpen")
	procSLClose            = slc.NewProc("SLClose")
	procSLGetLicensingInfo = slc.NewProc("SLGetLicensingStatusInformation")
)

// windowsAppID is the application ID of Windows in the licensing service.
var windowsAppID = windows.GUID{Data1: 0x55c92734, Data2: 0xd682, Data3: 0x4d71, Data4: [8]byte{0x98, 0x3e, 0xd6, 0xec, 0x3f, 0x16, 0x05, 0x9f}}

// slStatus is SL_LICENSING_STATUS.
type slStatus struct {
	SkuID         windows.GUID
	Status        uint32
	GraceTime     uint32
	TotalGrace    uint32
	Reason        int32
	ValidityUntil uint64
}

// readLicense reads the edition from the registry and, for an evaluation, the
// end from the licensing service. Any failure of the second leaves the end out.
func readLicense() *api.License {
	licMu.Lock()
	defer licMu.Unlock()
	if licAt.IsZero() || time.Since(licAt) > licenseTTL {
		licVal, licAt = readLicenseNow(), time.Now()
	}
	return licVal
}

// The answer is kept for a while: /v1/info is asked at every up and check, and
// the licensing service is not cheap.
const licenseTTL = 10 * time.Minute

var (
	licMu  sync.Mutex
	licAt  time.Time
	licVal *api.License
)

func readLicenseNow() *api.License {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	edition, _, _ := k.GetStringValue("EditionID")
	var entries []slStatus
	if api.IsEvaluationEdition(edition) {
		entries = licensingStatus()
	}
	es := make([]slEntry, 0, len(entries))
	for _, e := range entries {
		es = append(es, slEntry{Status: e.Status, GraceMinutes: e.GraceTime, ValidityUntil: e.ValidityUntil})
	}
	return licenseOf(edition, es, time.Now())
}

func licensingStatus() []slStatus {
	if procSLOpen.Find() != nil || procSLGetLicensingInfo.Find() != nil {
		return nil
	}
	var h uintptr
	if r, _, _ := procSLOpen.Call(uintptr(unsafe.Pointer(&h))); r != 0 {
		return nil
	}
	defer procSLClose.Call(h)
	var n uint32
	var p *slStatus
	r, _, _ := procSLGetLicensingInfo.Call(h, uintptr(unsafe.Pointer(&windowsAppID)), 0, 0, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&p)))
	if r != 0 || p == nil || n == 0 || n > 256 {
		return nil
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(p)))
	out := make([]slStatus, n)
	copy(out, unsafe.Slice(p, n))
	return out
}
