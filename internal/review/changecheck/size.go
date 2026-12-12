package changecheck

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// The ids of the checks on how much a change does.
const (
	CheckSize   = "CC-SIZE"
	CheckDelete = "CC-DELETE"
	CheckLarge  = "CC-LARGE"
)

// Size is CC-SIZE: a change of more files, or more lines added and
// removed, than review.changes.maxFiles and maxLines. It is noted (info),
// with the advice to split it: a large change is hard to review well.
type Size struct{}

// ID is CheckSize.
func (Size) ID() string { return CheckSize }

// Run counts the files and the lines the change set records.
func (Size) Run(_ context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	maxFiles := orLimit(in.Config.MaxFiles, DefaultMaxFiles)
	maxLines := orLimit(in.Config.MaxLines, DefaultMaxLines)
	added, removed := in.CS.Lines()
	var over []string
	if n := len(in.CS.Files); n > maxFiles {
		over = append(over, fmt.Sprintf("%d files, more than %d", n, maxFiles))
	}
	if n := added + removed; n > maxLines {
		over = append(over, fmt.Sprintf("%d lines added and removed, more than %d", n, maxLines))
	}
	if len(over) == 0 {
		return nil
	}
	return []domain.ChangeFinding{{Severity: domain.SeverityInfo, Message: "A large change: " +
		strings.Join(over, ", and ") + ". It is hard to review well; consider splitting such work into smaller changes."}}
}

// minFolderDeletes is the fewest files deleted from one folder that can be
// a large share of it. Deleting one file is the most ordinary of changes,
// and is all of a folder that held one.
const minFolderDeletes = 2

// Delete is CC-DELETE: a change that deletes more files than
// review.changes.maxDeletes, or more than 30% of the files of one folder.
// A reviewer must look (suspicious): a wide deletion can be a mistake, or
// a way to make the tests and checks pass.
type Delete struct{}

// ID is CheckDelete.
func (Delete) ID() string { return CheckDelete }

// Run counts the files deleted, in all and folder by folder; a folder is
// the files directly in it. How many files a folder held comes from
// Input.FolderFiles, and is at least as many as the change set shows were
// there.
func (Delete) Run(_ context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	maxDeletes := orLimit(in.Config.MaxDeletes, DefaultMaxDeletes)
	deleted, held := map[string]int{}, map[string]int{}
	total := 0
	for _, f := range in.CS.Files {
		switch f.Op {
		case domain.FileDeleted:
			total++
			deleted[path.Dir(f.Path)]++
			held[path.Dir(f.Path)]++
		case domain.FileModified:
			held[path.Dir(f.Path)]++
		case domain.FileRenamed:
			held[path.Dir(f.OldPath)]++
		}
	}
	var out []domain.ChangeFinding
	if total > maxDeletes {
		out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious,
			Message: fmt.Sprintf("Deletes %d files, more than %d.", total, maxDeletes)})
	}
	for _, dir := range slices.Sorted(maps.Keys(deleted)) {
		n, had, known := deleted[dir], held[dir], false
		if in.FolderFiles != nil {
			if c, ok := in.FolderFiles(dir); ok {
				had, known = max(had, c), true
			}
		}
		// More than 30%: n/had > 3/10.
		if n < minFolderDeletes || n*10 <= had*3 {
			continue
		}
		msg := fmt.Sprintf("Deletes %d of the %d files this folder held, more than 30%%.", n, had)
		if !known {
			msg = fmt.Sprintf("Deletes %d files of this folder, which held at least %d; how many more is not known, "+
				"so this may be less than 30%% of them.", n, had)
		}
		out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: folderPath(dir), Message: msg})
	}
	return out
}

// folderPath names a folder in a finding: with a slash at the end, so it
// does not read as a file, and "./" for the root.
func folderPath(dir string) string {
	if dir == "." {
		return "./"
	}
	return dir + "/"
}

// Large is CC-LARGE: a file of which no copy was kept, on one side at
// least. It cannot be shown, read by the checks, or reverted, so a
// reviewer must look (suspicious).
type Large struct{}

// ID is CheckLarge.
func (Large) ID() string { return CheckLarge }

// Run checks each file the change set marks as too large.
func (Large) Run(_ context.Context, in Input, _ []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	for _, f := range sortedFiles(in.CS.Files) {
		if f.TooLarge {
			out = append(out, domain.ChangeFinding{Severity: domain.SeveritySuspicious, Path: f.Path,
				Message: "No copy of this file was kept (it is over changes.maxFileBytes, or could not be read), so it " +
					"cannot be shown, checked line by line or reverted."})
		}
	}
	return out
}
