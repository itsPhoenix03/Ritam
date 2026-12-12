package changes

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// linkFolder makes link a junction to the folder target, through the
// Win32 call that sets a reparse point, so no shell is started and no
// privilege is needed (a symbolic link needs one).
func linkFolder(t *testing.T, target, link string) {
	t.Helper()
	abs, err := filepath.Abs(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(link, 0o700); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(link)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	sub := utf16.Encode([]rune(`\??\` + abs))
	show := utf16.Encode([]rune(abs))
	// REPARSE_DATA_BUFFER for a mount point: the tag, the data length, a
	// reserved word, then the offsets and lengths of the two names, in
	// bytes, and the names, each ended by a NUL.
	var names []uint16
	names = append(append(append(append(names, sub...), 0), show...), 0)
	data := make([]byte, 8+len(names)*2)
	binary.LittleEndian.PutUint16(data[0:], 0)
	binary.LittleEndian.PutUint16(data[2:], uint16(len(sub)*2))
	binary.LittleEndian.PutUint16(data[4:], uint16((len(sub)+1)*2))
	binary.LittleEndian.PutUint16(data[6:], uint16(len(show)*2))
	for i, c := range names {
		binary.LittleEndian.PutUint16(data[8+2*i:], c)
	}
	buf := make([]byte, 8+len(data))
	binary.LittleEndian.PutUint32(buf[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buf[4:], uint16(len(data)))
	copy(buf[8:], data)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, (*byte)(unsafe.Pointer(&buf[0])),
		uint32(len(buf)), nil, 0, &n, nil); err != nil {
		t.Fatal(err)
	}
}
