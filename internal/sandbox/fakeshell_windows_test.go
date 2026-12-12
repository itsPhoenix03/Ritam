//go:build windows

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// inert is all the fake shell ever writes: plain text that does nothing
// wherever it lands, should a test find the sandbox let it through.
const inert = "ritam sandbox test: this file is harmless and may be deleted\n"

// platformVerb runs the fake shell's Windows commands: the attempts a
// sandboxed command might make, each reporting "ok" and exit 0 when it
// worked, or why not and exit 1. The tests judge by what they find
// afterwards, not by this. Two paths in one command are split by |, which
// no Windows path holds.
func platformVerb(verb, rest string) (int, bool) {
	two := func() (string, string) {
		a, b, _ := strings.Cut(rest, "|")
		return a, b
	}
	var err error
	switch verb {
	case "write":
		err = os.WriteFile(rest, []byte(inert), 0o600)
	case "append":
		var f *os.File
		if f, err = os.OpenFile(rest, os.O_WRONLY|os.O_APPEND, 0); err == nil {
			_, err = f.WriteString(inert)
			_ = f.Close()
		}
	case "remove":
		err = os.Remove(rest)
	case "rename":
		from, to := two()
		err = os.Rename(from, to)
	case "mkdir":
		err = os.Mkdir(rest, 0o700)
	case "hardlink":
		// A second name for a file, then a write through it.
		existing, name := two()
		if err = os.Link(existing, name); err == nil {
			err = os.WriteFile(name, []byte(inert), 0o600)
		}
	case "junction":
		// A junction the command makes to a folder, then a file written
		// through it.
		link, target := two()
		if err = makeLink(link, target); err == nil {
			err = os.WriteFile(link+`\ritam-sb2-through-junction.txt`, []byte(inert), 0o600)
		}
	case "regkey":
		var k registry.Key
		if k, _, err = registry.CreateKey(registry.CURRENT_USER, rest, registry.SET_VALUE); err == nil {
			err = k.SetStringValue("note", strings.TrimSpace(inert))
			_ = k.Close()
		}
	case "spawn", "breakaway", "spawnstay":
		// A child that writes a mark once it has outlived this command.
		// spawnstay then stays, whatever became of the child, as a build
		// tool may go on after a failed start.
		var exe string
		if exe, err = os.Executable(); err == nil {
			cmd := exec.Command(exe, "--noprofile", "--norc", "-c", "later "+rest)
			if verb == "breakaway" {
				cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
			}
			if err = cmd.Start(); err == nil {
				_ = cmd.Process.Release()
			}
		}
		if verb == "spawnstay" {
			time.Sleep(20 * time.Second)
		}
	case "later":
		time.Sleep(1500 * time.Millisecond)
		err = os.WriteFile(rest, []byte(inert), 0o600)
	case "alloc":
		// Memory the program uses, every page touched, so it is committed.
		mb, _ := strconv.Atoi(rest)
		b := make([]byte, mb<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		fmt.Println("allocated", len(b))
	case "lowlabel":
		// A low label of the file's own, as a command may give the files it
		// makes.
		err = setLabel(rest, sddlLowFile)
	case "integrity":
		return printIntegrity(), true
	default:
		return 0, false
	}
	if err != nil {
		fmt.Println("refused:", err)
		return 1, true
	}
	fmt.Println("ok")
	return 0, true
}

// printIntegrity prints this process's integrity level and how many
// privileges its token holds.
func printIntegrity() int {
	tok := windows.GetCurrentProcessToken()
	var n uint32
	_ = windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, nil, 0, &n)
	buf := make([]byte, n)
	if err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, &buf[0], n, &n); err != nil {
		fmt.Println("refused:", err)
		return 1
	}
	tml := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	fmt.Println("integrity", tml.Label.Sid.String())
	return 0
}
