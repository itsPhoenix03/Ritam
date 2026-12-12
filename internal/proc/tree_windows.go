//go:build windows

package proc

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// prepareTree readies cmd so its whole tree can be ended later: it starts
// suspended, so startTree can put it in a job object before it runs, and so
// before it can start anything that would escape the job. It keeps what
// SysProcAttr already holds, such as the command line built for cmd.exe.
func prepareTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
}

var ntResumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

// assignToJob is windows.AssignProcessToJobObject; a test replaces it to
// make putting the program in its job fail.
var assignToJob = windows.AssignProcessToJobObject

// hasJobObjects says a run can be confined by its job object's limits
// (Confinement.InJob).
const hasJobObjects = true

// processTree is one run's program and everything it starts: a job object
// that ends every process still in it when closed.
type processTree struct{ job windows.Handle }

// startTree puts the just-started, suspended cmd in a job object, gives the
// job to inJob when there is one, and lets the program run. A program that
// cannot be put in the job, confined by inJob, or resumed, is killed before
// it runs, and the error says why: outside the job, what it started could
// not be ended with it, and would go on changing files after the caller had
// checked them; unconfined, it would run with more than it was given.
func startTree(cmd *exec.Cmd, inJob func(job uintptr) error) (*processTree, error) {
	// By id, but safely: exec holds the suspended process's handle, so the
	// id cannot have gone to another process.
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME,
		false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("cannot open the program's process to put it in a job object: %w", err)
	}
	defer windows.CloseHandle(h)
	job, err := windows.CreateJobObject(nil, nil)
	if err == nil {
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
			BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
				LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
			},
		}
		_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		if err == nil {
			err = assignToJob(job, h)
		}
		if err != nil {
			_ = windows.CloseHandle(job)
		}
	}
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("cannot put the program in a job object, so the processes it starts could not be ended with it: %w", err)
	}
	t := &processTree{job: job}
	if inJob != nil {
		if err := inJob(uintptr(job)); err != nil {
			// Killed by its handle as well as by the job: inJob may have
			// replaced the job's limits, kill-on-close among them.
			_ = cmd.Process.Kill()
			t.end()
			return nil, fmt.Errorf("cannot confine the program in its job object: %w", err)
		}
	}
	if status, _, _ := ntResumeProcess.Call(uintptr(h)); status != 0 {
		// Left suspended, it would only wait for the timeout. Closing the
		// job ends it, since it is in the job.
		t.end()
		return nil, fmt.Errorf("cannot resume the program (NTSTATUS %#x)", status)
	}
	return t, nil
}

// kill ends every process in the tree at once, for a cancel or a timeout.
//
// Killing only the direct child is not enough on Windows. A batch file runs
// in cmd.exe, so the real program is cmd.exe's child, and it inherits stdout
// and stderr; any program may start others. Killing cmd.exe once left an
// npm-installed CLI's node process running, holding the pipes open: the
// caller blocked until node finished on its own (29 seconds in the run that
// exposed this) and node kept working -- and spending -- after the task it
// belonged to had ended. The job is named by its handle, never by a process
// id, which Windows reuses once a process is gone, so nothing outside the
// run can be hit.
func (t *processTree) kill() error {
	return windows.TerminateJobObject(t.job, 1)
}

// end ends whatever the run left running once the program itself has
// exited: a command it put in the background, a process a command started.
// Left running, such a process could change files after the caller checked
// them, or keep working -- and spending -- after the run.
func (t *processTree) end() {
	if t != nil && t.job != 0 {
		_ = windows.CloseHandle(t.job)
		t.job = 0
	}
}
