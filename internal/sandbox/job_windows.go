//go:build windows

package sandbox

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The keys a job's completion port gets: one for the job's own messages,
// one for the message that ends the watch.
const (
	jobKey  = 1
	stopKey = 2
)

// uiRestrictions keep a sandboxed tree off the user's desktop: no other
// desktop, no display or system settings, no logging off, no clipboard,
// no window or atom of a process outside the job.
const uiRestrictions = windows.JOB_OBJECT_UILIMIT_DESKTOP | windows.JOB_OBJECT_UILIMIT_DISPLAYSETTINGS |
	windows.JOB_OBJECT_UILIMIT_EXITWINDOWS | windows.JOB_OBJECT_UILIMIT_GLOBALATOMS |
	windows.JOB_OBJECT_UILIMIT_HANDLES | windows.JOB_OBJECT_UILIMIT_READCLIPBOARD |
	windows.JOB_OBJECT_UILIMIT_WRITECLIPBOARD | windows.JOB_OBJECT_UILIMIT_SYSTEMPARAMETERS

// confineJob sets l and the UI restrictions on the job a command was put
// in, while nothing in it has run, and returns a completion port that
// receives the job's messages, so the watch can tell which limit ended the
// command.
//
// The job's limits replace the launcher's, so ending every process in it
// when its last handle closes is set again, and so is dying on an
// unhandled exception rather than waiting on an error dialog nobody sees.
// Leaving the job is never allowed, silently or on request: a process
// outside it would outlive the command and its limits.
func confineJob(job windows.Handle, l Limits) (port windows.Handle, err error) {
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	flags := uint32(windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION)
	if l.MaxProcesses > 0 {
		flags |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
		info.BasicLimitInformation.ActiveProcessLimit = l.MaxProcesses
	}
	if l.MemoryBytes > 0 {
		if uint64(uintptr(l.MemoryBytes)) != l.MemoryBytes {
			return 0, fmt.Errorf("sandbox: a memory limit of %d bytes is more than this platform can set", l.MemoryBytes)
		}
		flags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(l.MemoryBytes)
	}
	info.BasicLimitInformation.LimitFlags = flags
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return 0, fmt.Errorf("sandbox: set the job's limits: %w", err)
	}
	ui := windows.JOBOBJECT_BASIC_UI_RESTRICTIONS{UIRestrictionsClass: uiRestrictions}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectBasicUIRestrictions,
		uintptr(unsafe.Pointer(&ui)), uint32(unsafe.Sizeof(ui))); err != nil {
		return 0, fmt.Errorf("sandbox: set the job's UI restrictions: %w", err)
	}
	if l.CPUPercent > 0 {
		// The rate is in hundredths of a percent of the whole machine.
		rate := jobCPURateControl{ControlFlags: jobCPURateControlEnable | jobCPURateControlHardCap, CPURate: l.CPUPercent * 100}
		if _, err := windows.SetInformationJobObject(job, windows.JobObjectCpuRateControlInformation,
			uintptr(unsafe.Pointer(&rate)), uint32(unsafe.Sizeof(rate))); err != nil {
			return 0, fmt.Errorf("sandbox: set the job's CPU cap: %w", err)
		}
	}
	port, err = windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
	if err != nil {
		return 0, fmt.Errorf("sandbox: make the job's completion port: %w", err)
	}
	assoc := jobAssociateCompletionPort{CompletionKey: jobKey, CompletionPort: port}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectAssociateCompletionPortInformation,
		uintptr(unsafe.Pointer(&assoc)), uint32(unsafe.Sizeof(assoc))); err != nil {
		_ = windows.CloseHandle(port)
		return 0, fmt.Errorf("sandbox: watch the job's limits: %w", err)
	}
	return port, nil
}

// limitOf is the reason ExitStatus.Killed gives for a job message that
// says a limit was reached, or "" for any other message.
func limitOf(msg uint32) string {
	switch msg {
	case jobMsgJobMemoryLimit:
		return "limit:memory"
	case jobMsgActiveProcessLimit:
		return "limit:processes"
	}
	return ""
}
