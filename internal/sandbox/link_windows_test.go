//go:build windows

package sandbox

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// makeLink makes link point at the folder target. On Windows it is a
// junction, which needs no special rights, made here rather than with
// mklink so no test starts cmd.exe.
func makeLink(link, target string) error {
	target, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if err := os.Mkdir(link, 0o700); err != nil {
		return err
	}
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(link), windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	// A mount-point reparse buffer: the substitute name in NT form, then
	// the name shown, each ended by a NUL.
	sub := utf16.Encode([]rune(`\??\` + target))
	shown := utf16.Encode([]rune(target))
	names := make([]uint16, 0, len(sub)+len(shown)+2)
	names = append(append(append(append(names, sub...), 0), shown...), 0)
	dataLen := 8 + 2*len(names)
	buf := make([]byte, 8+dataLen)
	le := binary.LittleEndian
	le.PutUint32(buf[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	le.PutUint16(buf[4:], uint16(dataLen))
	le.PutUint16(buf[8:], 0)                       // substitute name offset
	le.PutUint16(buf[10:], uint16(2*len(sub)))     // substitute name length
	le.PutUint16(buf[12:], uint16(2*(len(sub)+1))) // shown name offset
	le.PutUint16(buf[14:], uint16(2*len(shown)))   // shown name length
	for i, c := range names {
		le.PutUint16(buf[16+2*i:], c)
	}
	var returned uint32
	return windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, (*byte)(unsafe.Pointer(&buf[0])),
		uint32(len(buf)), nil, 0, &returned, nil)
}
