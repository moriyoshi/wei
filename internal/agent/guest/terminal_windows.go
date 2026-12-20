//go:build windows

package guest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// UNPROVEN until run on a Windows machine: written from the documentation of
// the pseudo console (CreatePseudoConsole, PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE).

func init() { startPlatformTerminal = startHostedConPTY }

// conPTY is PowerShell on a pseudo console, made by the process that runs it
// (the conpty-host helper, which runs as the user). It lives in a process of
// the session, not in the agent's service, so that an upgrade of the service
// does not cut it.
//
// The pseudo console and its client must be of the same account. When the
// service (LocalSystem) makes the pseudo console and starts PowerShell as the
// user on it, the console works for output and input but PowerShell's
// ReadConsoleOutput answers "Access is denied" (0x5): Get-ComputerInfo,
// Format-List and anything that reads the screen buffer fail. Found on a real
// Windows Server 2025; the same call made by the user for the user works.
type conPTY struct {
	hpc     windows.Handle
	in      *os.File // our end of the shell's input
	out     *os.File // our end of its output
	proc    windows.Handle
	job     *jobObject
	id      *winIdentity // nil: the shell is the process's own account
	exited  chan struct{}
	code    int
	closeMu sync.Once
	pcOnce  sync.Once
}

func newConPTY(spec api.ShellOpen, id *winIdentity) (*conPTY, error) {
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, fmt.Errorf("CreatePipe: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, fmt.Errorf("CreatePipe: %w", err)
	}
	var hpc windows.Handle
	size := windows.Coord{X: int16(spec.Cols), Y: int16(spec.Rows)}
	err := windows.CreatePseudoConsole(size, inR, outW, 0, &hpc)
	// The pseudo console has its own copies of its ends.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, fmt.Errorf("CreatePseudoConsole: %w", err)
	}
	t := &conPTY{hpc: hpc, id: id, exited: make(chan struct{}),
		in: os.NewFile(uintptr(inW), "conpty-in"), out: os.NewFile(uintptr(outR), "conpty-out")}
	fail := func(err error) (*conPTY, error) { t.release(); return nil, err }

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(fmt.Errorf("attribute list: %w", err))
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&hpc)), unsafe.Sizeof(hpc)); err != nil {
		return fail(fmt.Errorf("attribute list: %w", err))
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrs.List()

	sys32, _ := windows.GetSystemDirectory()
	if sys32 == "" {
		sys32 = `C:\Windows\System32`
	}
	exe := sys32 + `\WindowsPowerShell\v1.0\powershell.exe`
	cmdline, err := windows.UTF16PtrFromString(`"` + exe + `" -NoLogo`)
	if err != nil {
		return fail(err)
	}
	appName, _ := windows.UTF16PtrFromString(exe)
	var dirp, envp *uint16
	if id != nil {
		dir := `C:\`
		if id.Profile != "" {
			dir = id.Profile
		}
		dirp, _ = windows.UTF16PtrFromString(dir)
		if env := envBlockOf(id.Env); len(env) > 0 {
			envp = &env[0]
		}
	}
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if id == nil {
		dirp = nil
	}
	// The session program's own standard handles are the pipes to the host. A
	// child made while they are set takes them as its own, whatever the
	// pseudo console says (the first run on a real machine: the shell's prompt
	// arrived in the session's byte stream and ended it). A service has no
	// standard handles and the pseudo console works there, so make the child
	// see none.
	err = withoutStdHandles(func() error {
		if id == nil {
			return windows.CreateProcess(appName, cmdline, nil, nil, false, flags, envp, dirp, &si.StartupInfo, &pi)
		}
		return windows.CreateProcessAsUser(id.Token, appName, cmdline, nil, nil, false, flags, envp, dirp, &si.StartupInfo, &pi)
	})
	if err != nil {
		return fail(fmt.Errorf("CreateProcess: %w", err))
	}
	t.proc = pi.Process
	// In a job that ends with its handle, so that what the shell started ends
	// with it; assigned while the process is still suspended.
	// Without the job "everything ends with the shell" would not hold, so
	// there is no terminal then rather than one that leaves things behind.
	j, jerr := newKillOnCloseJob()
	if jerr == nil {
		if jerr = windows.AssignProcessToJobObject(j.h, pi.Process); jerr != nil {
			j.close()
		}
	}
	if jerr != nil {
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Thread)
		t.proc = 0
		windows.CloseHandle(pi.Process)
		return fail(fmt.Errorf("job object: %w", jerr))
	}
	t.job = j
	windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)
	go t.watch()
	return t, nil
}

var createMu sync.Mutex

// withoutStdHandles runs f while this process's standard handles (the ones a
// child process is given) are empty; the program's own files keep what they
// hold, so nothing it writes is lost.
func withoutStdHandles(f func() error) error {
	createMu.Lock()
	defer createMu.Unlock()
	ids := [...]uint32{windows.STD_INPUT_HANDLE, windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE}
	var saved [len(ids)]windows.Handle
	for i, id := range ids {
		saved[i], _ = windows.GetStdHandle(id)
		_ = windows.SetStdHandle(id, 0)
	}
	defer func() {
		for i, id := range ids {
			_ = windows.SetStdHandle(id, saved[i])
		}
	}()
	return f()
}

// envBlockOf is the UTF-16 environment block of CreateProcess.
func envBlockOf(env []string) []uint16 {
	var b []uint16
	for _, kv := range env {
		if kv == "" {
			continue
		}
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	if len(b) == 0 {
		return nil
	}
	return append(b, 0)
}

// watch notes the shell's end and closes the pseudo console, which is what ends
// the output pipe (it stays open after the shell exits until then).
func (t *conPTY) watch() {
	windows.WaitForSingleObject(t.proc, windows.INFINITE)
	var code uint32
	_ = windows.GetExitCodeProcess(t.proc, &code)
	t.code = int(int32(code))
	close(t.exited)
	t.closePseudoConsole()
}

func (t *conPTY) closePseudoConsole() {
	t.pcOnce.Do(func() {
		// It may wait for its output to be read: don't hold the caller.
		go windows.ClosePseudoConsole(t.hpc)
	})
}

func (t *conPTY) Read(p []byte) (int, error) {
	n, err := t.out.Read(p)
	if err != nil && err != io.EOF {
		// The pipe breaks when the console is closed: the end of the output.
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, os.ErrClosed) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
			err = io.EOF
		}
	}
	return n, err
}

func (t *conPTY) Write(p []byte) (int, error) { return t.in.Write(p) }

func (t *conPTY) Resize(cols, rows int) error {
	return windows.ResizePseudoConsole(t.hpc, windows.Coord{X: int16(cols), Y: int16(rows)})
}

// Wait returns the shell's exit status.
func (t *conPTY) Wait() (int, error) {
	<-t.exited
	return t.code, nil
}

// Close ends the shell and everything it started, and releases the console.
func (t *conPTY) Close() error {
	t.closeMu.Do(func() {
		if t.job != nil {
			t.job.terminate()
		} else if t.proc != 0 {
			windows.TerminateProcess(t.proc, 1)
		}
		t.closePseudoConsole()
		t.in.Close()
		go func() {
			<-t.exited
			t.release()
		}()
	})
	return nil
}

func (t *conPTY) release() {
	if t.in != nil {
		t.in.Close()
	}
	if t.out != nil {
		t.out.Close()
	}
	if t.proc != 0 {
		windows.CloseHandle(t.proc)
		t.proc = 0
	}
	if t.job != nil {
		t.job.close()
		t.job = nil
	}
	if t.id != nil {
		t.id.Close()
		t.id = nil
	}
}

// ---- the helper and the end of the service ----

// hostedConPTY is the terminal as the session program sees it: the helper
// `wei-agent conpty-host`, started as the user, with a pseudo
// console of its own (conPTY above).
type hostedConPTY struct {
	proc    windows.Handle
	job     *jobObject
	in      *os.File
	out     *os.File
	exited  chan struct{}
	code    int
	writeMu sync.Mutex
	closeMu sync.Once
}

func startHostedConPTY(spec api.ShellOpen) (Terminal, error) {
	if spec.User == "" {
		return nil, errors.New("no user for the terminal")
	}
	id, err := openIdentity(spec.User)
	if err != nil {
		return nil, err
	}
	defer id.Close()
	return newHostedConPTY(spec, id)
}

func newHostedConPTY(spec api.ShellOpen, id *winIdentity) (*hostedConPTY, error) {
	inh := func() *windows.SecurityAttributes {
		sa := &windows.SecurityAttributes{InheritHandle: 1}
		sa.Length = uint32(unsafe.Sizeof(*sa))
		return sa
	}
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, inh(), 0); err != nil {
		return nil, fmt.Errorf("CreatePipe: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, inh(), 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, fmt.Errorf("CreatePipe: %w", err)
	}
	// Our ends are not for the helper.
	windows.SetHandleInformation(inW, windows.HANDLE_FLAG_INHERIT, 0)
	windows.SetHandleInformation(outR, windows.HANDLE_FLAG_INHERIT, 0)
	nul, nerr := windows.CreateFile(windows.StringToUTF16Ptr("NUL"), windows.GENERIC_WRITE, windows.FILE_SHARE_WRITE, inh(), windows.OPEN_EXISTING, 0, 0)
	if nerr != nil {
		nul = 0
	}
	defer func() {
		windows.CloseHandle(inR)
		windows.CloseHandle(outW)
		if nul != 0 {
			windows.CloseHandle(nul)
		}
	}()
	fail := func(err error) (*hostedConPTY, error) {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	// Only the three handles go to the helper, not whatever else the session
	// program holds that can be inherited.
	list := []windows.Handle{inR, outW}
	if nul != 0 {
		list = append(list, nul)
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fail(fmt.Errorf("attribute list: %w", err))
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&list[0]), uintptr(len(list))*unsafe.Sizeof(list[0])); err != nil {
		return fail(fmt.Errorf("attribute list: %w", err))
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrs.List()
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = inR, outW, nul

	exe := helperExe()
	cmdline, _ := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" conpty-host %d %d`, exe, spec.Cols, spec.Rows))
	app, _ := windows.UTF16PtrFromString(exe)
	dir := `C:\`
	if id.Profile != "" {
		dir = id.Profile
	}
	dirp, _ := windows.UTF16PtrFromString(dir)
	var envp *uint16
	if env := envBlockOf(id.Env); len(env) > 0 {
		envp = &env[0]
	}
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED | windows.DETACHED_PROCESS)
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(id.Token, app, cmdline, nil, nil, true, flags, envp, dirp, &si.StartupInfo, &pi); err != nil {
		return fail(fmt.Errorf("CreateProcessAsUser: %w", err))
	}
	// In a job that ends with its handle, so that what the shell started ends
	// with it; assigned while the helper is still suspended.
	j, jerr := newKillOnCloseJob()
	if jerr == nil {
		if jerr = windows.AssignProcessToJobObject(j.h, pi.Process); jerr != nil {
			j.close()
		}
	}
	if jerr != nil {
		windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Thread)
		windows.CloseHandle(pi.Process)
		return fail(fmt.Errorf("job object: %w", jerr))
	}
	windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)
	t := &hostedConPTY{proc: pi.Process, job: j, exited: make(chan struct{}),
		in: os.NewFile(uintptr(inW), "conpty-host-in"), out: os.NewFile(uintptr(outR), "conpty-host-out")}
	go func() {
		windows.WaitForSingleObject(t.proc, windows.INFINITE)
		var code uint32
		_ = windows.GetExitCodeProcess(t.proc, &code)
		t.code = int(int32(code))
		close(t.exited)
	}()
	return t, nil
}

func (t *hostedConPTY) Read(p []byte) (int, error) {
	n, err := t.out.Read(p)
	if err != nil && err != io.EOF {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, os.ErrClosed) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
			err = io.EOF
		}
	}
	return n, err
}

func (t *hostedConPTY) Write(p []byte) (int, error) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	for off := 0; off < len(p); {
		n := len(p) - off
		if n > conptyMax {
			n = conptyMax
		}
		if _, err := t.in.Write(conptyDataFrame(p[off : off+n])); err != nil {
			return off, err
		}
		off += n
	}
	return len(p), nil
}

func (t *hostedConPTY) Resize(cols, rows int) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	_, err := t.in.Write(conptyResizeFrame(cols, rows))
	return err
}

func (t *hostedConPTY) Wait() (int, error) {
	<-t.exited
	return t.code, nil
}

// Close ends the helper, the shell and everything it started.
func (t *hostedConPTY) Close() error {
	t.closeMu.Do(func() {
		t.job.terminate()
		t.in.Close()
		go func() {
			<-t.exited
			t.out.Close()
			t.job.close()
			windows.CloseHandle(t.proc)
		}()
	})
	return nil
}

// ConPTYHostMain is `wei-agent conpty-host COLS ROWS`: it runs as
// the user, makes the pseudo console, starts PowerShell on it and carries the
// terminal's bytes (in: framed, out: as they are) until it exits, with the
// shell's exit status.
func ConPTYHostMain(args []string, in io.Reader, out io.Writer) int {
	var cols, rows int
	if len(args) != 2 {
		return 2
	}
	if _, err := fmt.Sscanf(args[0]+" "+args[1], "%d %d", &cols, &rows); err != nil || cols < 1 || rows < 1 || cols > 0x7fff || rows > 0x7fff {
		return 2
	}
	t, err := newConPTY(api.ShellOpen{Cols: cols, Rows: rows}, nil)
	if err != nil {
		fmt.Fprintf(out, "terminal: %v\r\n", err)
		return 1
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, t)
		close(done)
	}()
	go func() {
		defer t.Close()
		for {
			kind, data, c, r, err := readConptyFrame(in)
			if err != nil {
				return
			}
			if kind == conptyResize {
				_ = t.Resize(c, r)
			} else if _, err := t.Write(data); err != nil {
				return
			}
		}
	}()
	code, _ := t.Wait()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	return code
}
