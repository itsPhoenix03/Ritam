package domain

// FileOp is what a change did to one file.
type FileOp string

const (
	FileAdded    FileOp = "add"
	FileModified FileOp = "modify"
	FileDeleted  FileOp = "delete"
	FileRenamed  FileOp = "rename"
)

// FileChange is what happened to one file, link or other entry between two
// snapshots of a folder tree. A hash is "sha256:<hex>" of the content (of
// the target, for a link), and "" where the entry is absent or its content
// could not be read (a pipe, a link whose target cannot be read). A mode is
// an fs.FileMode. A change of mode alone is a modification with equal
// hashes.
type FileChange struct {
	Path    string `json:"path"`              // slash-separated, relative to the root
	OldPath string `json:"oldPath,omitempty"` // renames
	Op      FileOp `json:"op"`
	OldHash string `json:"oldHash,omitempty"`
	NewHash string `json:"newHash,omitempty"`
	OldSize int64  `json:"oldSize,omitempty"`
	NewSize int64  `json:"newSize,omitempty"`
	OldMode uint32 `json:"oldMode,omitempty"`
	NewMode uint32 `json:"newMode,omitempty"`
	Binary  bool   `json:"binary,omitempty"`
	Added   int    `json:"added,omitempty"` // lines; text files only
	Removed int    `json:"removed,omitempty"`
	// TooLarge is a file over changes.maxFileBytes: no content was kept, so
	// it cannot be shown or reverted.
	TooLarge bool `json:"tooLarge,omitempty"`
	// Ignored is a file .gitignore ignores, on either side: its hash was
	// taken but no content kept, so there is no diff.
	Ignored bool `json:"ignored,omitempty"`
}
