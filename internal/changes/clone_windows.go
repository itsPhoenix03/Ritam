package changes

import "os"

// cloneFile is nil on Windows: every file is copied. Windows can clone a
// file's blocks (FSCTL_DUPLICATE_EXTENTS_TO_FILE) only on ReFS and Dev
// Drives; the NTFS drives ritam has run on cannot, and a clone that could
// not be tried here could hand an agent's lane a file that differs from
// the workspace's unseen.
var cloneFile func(lane *os.Root, name string, src *os.File) error
