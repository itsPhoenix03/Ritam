package changes

import (
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// setModTime sets the modification time of the file open as f, through
// its handle, and reports that it did. Setting it by name through an
// os.Root opens the file again, which on Windows took about 3 ms a file
// while a virus scanner looked at it: most of a large lane's time. A time
// set on a handle stays when the handle is closed.
func setModTime(f *os.File, mt time.Time) (bool, error) {
	ft := windows.NsecToFiletime(mt.UnixNano())
	return true, windows.SetFileTime(windows.Handle(f.Fd()), nil, nil, &ft)
}
