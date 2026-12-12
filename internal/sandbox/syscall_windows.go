//go:build windows

package sandbox

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// What golang.org/x/sys/windows does not declare.

// procCreateRestrictedToken is CreateRestrictedToken:
// https://learn.microsoft.com/en-us/windows/win32/api/securitybaseapi/nf-securitybaseapi-createrestrictedtoken
var procCreateRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

// CreateRestrictedToken's flags.
const (
	// disableMaxPrivilege removes every privilege but SeChangeNotify.
	disableMaxPrivilege = 0x1
	// luaToken filters an administrator's token as User Account Control
	// does.
	luaToken = 0x4
)

// createRestrictedToken makes a restricted copy of existing with flags,
// disabling no group and restricting to no SID.
func createRestrictedToken(existing windows.Token, flags uint32) (windows.Token, error) {
	var t windows.Token
	r, _, err := procCreateRestrictedToken.Call(uintptr(existing), uintptr(flags), 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&t)))
	if r == 0 {
		return 0, err
	}
	return t, nil
}

// jobAssociateCompletionPort is JOBOBJECT_ASSOCIATE_COMPLETION_PORT:
// https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-jobobject_associate_completion_port
type jobAssociateCompletionPort struct {
	CompletionKey  uintptr
	CompletionPort windows.Handle
}

// jobCPURateControl is JOBOBJECT_CPU_RATE_CONTROL_INFORMATION with its
// CpuRate member, the one of its union a hard cap uses:
// https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-jobobject_cpu_rate_control_information
type jobCPURateControl struct {
	ControlFlags uint32
	CPURate      uint32
}

// The CPU rate control flags.
const (
	jobCPURateControlEnable  = 0x1
	jobCPURateControlHardCap = 0x4
)

// The job object messages a completion port receives that say a limit was
// reached:
// https://learn.microsoft.com/en-us/windows/win32/api/winnt/ns-winnt-jobobject_associate_completion_port
const (
	jobMsgActiveProcessLimit = 3
	jobMsgJobMemoryLimit     = 10
)
