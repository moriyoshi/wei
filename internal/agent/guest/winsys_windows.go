//go:build windows

package guest

import (
	"fmt"
	"os"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Nothing here has run on a real Windows yet. Each function is a thin layer
// over one documented system call so that what is built on top of it can be
// tested with fakes.

var (
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	ntdll    = windows.NewLazySystemDLL("ntdll.dll")

	procGetOEMCP        = kernel32.NewProc("GetOEMCP")
	procGetTickCount64  = kernel32.NewProc("GetTickCount64")
	procNtResumeProcess = ntdll.NewProc("NtResumeProcess")
)

// oemCodePage is the code page programs write to a pipe in unless told
// otherwise.
func oemCodePage() uint32 {
	cp, _, _ := procGetOEMCP.Call()
	return uint32(cp)
}

// resumeProcess lets a process created suspended run. NtResumeProcess is
// undocumented but stable since Windows XP; the documented way needs the main
// thread's handle, which os/exec does not give.
func resumeProcess(h windows.Handle) error {
	r, _, _ := procNtResumeProcess.Call(uintptr(h))
	if r != 0 {
		return fmt.Errorf("NtResumeProcess: status %#x", r)
	}
	return nil
}

// uptime is the time since the system started.
func uptime() time.Duration {
	ms, _, _ := procGetTickCount64.Call()
	return time.Duration(ms) * time.Millisecond
}

// bootID identifies this boot: the instant it started, in whole seconds. The
// value can differ by a second or two between calls (uptime is measured on a
// coarse clock), so bootsDiffer compares with a margin.
func bootID() string {
	return strconv.FormatInt(time.Now().Add(-uptime()).Unix(), 10)
}

// startID identifies this start of the machine (see util_unix.go): the instant Windows started.
func startID() string { return bootID() }

// bootsDiffer reports whether two boot IDs are of different boots.
func bootsDiffer(a, b string) bool {
	x, err1 := strconv.ParseInt(a, 10, 64)
	y, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil {
		return false
	}
	d := x - y
	return d > 15 || d < -15
}

// processStart returns the creation time of a process as a number that
// identifies it among processes that had the same PID, and whether it is
// still running.
func processStart(pid int) (start uint64, running bool, err error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return 0, false, err
	}
	defer windows.CloseHandle(h)
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return 0, false, err
	}
	ev, _ := windows.WaitForSingleObject(h, 0)
	return uint64(c.HighDateTime)<<32 | uint64(c.LowDateTime), ev == uint32(windows.WAIT_TIMEOUT), nil
}

// ---- job objects ----

// jobObject is a Windows job object: a set of processes that can be ended
// together and counted. A process's children join its job, so a job holds the
// whole tree.
type jobObject struct{ h windows.Handle }

func newJobObject() (*jobObject, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	// No kill-on-close: a process the script started in the background must
	// outlive the runner, as it does on Linux.
	return &jobObject{h: h}, nil
}

// newKillOnCloseJob is a job whose processes end when its handle closes, which
// is when the agent ends, however it ends.
func newKillOnCloseJob() (*jobObject, error) {
	j, err := newJobObject()
	if err != nil {
		return nil, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(j.h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		j.close()
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return j, nil
}

// add puts the process with this PID into the job.
func (j *jobObject) add(pid int) error {
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(p)
	if err := windows.AssignProcessToJobObject(j.h, p); err != nil {
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return nil
}

// terminate ends every process of the job at once.
func (j *jobObject) terminate() error {
	if err := windows.TerminateJobObject(j.h, 1); err != nil {
		return fmt.Errorf("TerminateJobObject: %w", err)
	}
	return nil
}

type jobAccounting struct {
	TotalUserTime, TotalKernelTime, ThisPeriodTotalUserTime, ThisPeriodTotalKernelTime int64
	TotalPageFaultCount, TotalProcesses, ActiveProcesses, TotalTerminatedProcesses     uint32
}

// active is the number of processes still in the job.
func (j *jobObject) active() int {
	var a jobAccounting
	var n uint32
	if err := windows.QueryInformationJobObject(j.h, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&a)), uint32(unsafe.Sizeof(a)), &n); err != nil {
		return 0
	}
	return int(a.ActiveProcesses)
}

func (j *jobObject) close() { windows.CloseHandle(j.h) }

func selfExe() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return ""
}
