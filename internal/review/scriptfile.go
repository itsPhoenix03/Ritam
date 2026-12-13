package review

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"ritam/internal/review/facts"
)

// ScriptFiles is how the review reads the package.json, makefile or
// justfile a script runner reads, to check the script a call runs: files
// in the workspace root only, through ScriptReader. depth is how many
// levels of scripts are followed; 0, or no workspace, follows none.
func ScriptFiles(workspace string, depth int) facts.ScriptFiles {
	if workspace == "" || depth <= 0 {
		return facts.ScriptFiles{}
	}
	return facts.ScriptFiles{Depth: depth, Read: ScriptReader(workspace)}
}

// ScriptReader returns a reader of the files in the workspace root, for
// following scripts. The agent shapes these files, and they are read while
// a call waits on its hook, so the reader never waits and never strays: it
// opens a file below the root only, a link leading out of it refused (an
// os.Root), without waiting for a writer to a pipe put in a file's place,
// and reads a regular file only, of at most limit bytes. A missing file is
// an error wrapping fs.ErrNotExist.
func ScriptReader(workspace string) func(path string, limit int64) ([]byte, error) {
	return func(path string, limit int64) ([]byte, error) {
		rel, err := filepath.Rel(workspace, filepath.FromSlash(path))
		if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, errors.New("it is outside the workspace")
		}
		root, err := os.OpenRoot(workspace)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		f, err := root.OpenFile(rel, os.O_RDONLY|openNoWait, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !fileLike(info.Mode()) {
			return nil, errors.New("it is not a regular file")
		}
		if info.Size() > limit {
			return nil, fmt.Errorf("it is over %d KiB", limit>>10)
		}
		// The size may change between the check and the read: the read is
		// bounded as well.
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("it is over %d KiB", limit>>10)
		}
		return data, nil
	}
}
