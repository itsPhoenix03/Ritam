//go:build !windows

package sandbox

import "io/fs"

// Integrity labels exist only on Windows, so no sandbox here sets one. A
// record of labels found anyway, in a workspace copied from Windows, is
// reported by Cleanup and left as it is.

func putBackLabel(path, before string) error { return ErrUnsupported }

func clearLowLabels(root string, keep func(path string) (self, tree bool)) error {
	return ErrUnsupported
}

// isLink reports whether the file system entry is a link.
func isLink(info fs.FileInfo) bool { return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 }
