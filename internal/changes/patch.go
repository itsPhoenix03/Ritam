package changes

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"ritam/internal/domain"
)

// Patch renders a change set as a unified diff that git apply and patch -p1
// read: "--- a/<path>" and "+++ b/<path>" headers, /dev/null for the absent
// side of an added or deleted file, and hunks with three lines of context.
// A rename is written as the deletion of the old path and the addition of
// the new one, which both tools apply without git's rename headers.
//
// What cannot be shown as lines is said in a line starting with "#", which
// both tools pass over: a binary file ("Binary files ... differ", as git
// says it), a file whose line endings alone changed, a file longer than
// maxLines (old and new together), a file of which no copy was kept, one
// .gitignore ignores, a link, and a change of mode alone.
//
// Every content is read from blobs, whose reads check it against its hash,
// so the patch shows what the snapshots saw even if a file was changed
// since. A copy that is missing or damaged is an error, never a patch that
// leaves the file out without saying so.
func Patch(cs *domain.ChangeSet, blobs *BlobStore, maxLines int) ([]byte, error) {
	if maxLines <= 0 {
		maxLines = DefaultMaxDiffLines
	}
	p := &patcher{blobs: blobs, maxLines: maxLines}
	fmt.Fprintf(&p.out, "# %s\n", oneLine(cs.Summary()))
	for _, f := range cs.Files {
		if err := p.file(f); err != nil {
			return nil, fmt.Errorf("changes: the patch of %s: %s: %w", cs.ID, f.Path, err)
		}
	}
	return p.out.Bytes(), nil
}

type patcher struct {
	blobs    *BlobStore
	maxLines int
	out      bytes.Buffer
}

func (p *patcher) file(f domain.FileChange) error {
	old := f.Path
	if f.Op == domain.FileRenamed {
		old = f.OldPath
		p.note(old, "renamed to "+f.Path)
	}
	switch {
	case f.Ignored:
		p.note(f.Path, string(f.Op)+"; .gitignore ignores it, so no copy was kept")
		return nil
	case !plain(f.OldMode, f.Op == domain.FileAdded) || !plain(f.NewMode, f.Op == domain.FileDeleted):
		p.note(f.Path, string(f.Op)+"; a link, or something else that is not a file")
		return nil
	case f.TooLarge:
		p.note(f.Path, string(f.Op)+"; no copy was kept (over changes.maxFileBytes)")
		return nil
	}
	if f.Op == domain.FileModified && fs.FileMode(f.OldMode).Perm() != fs.FileMode(f.NewMode).Perm() {
		p.note(f.Path, fmt.Sprintf("mode changed from %#o to %#o", fs.FileMode(f.OldMode).Perm(),
			fs.FileMode(f.NewMode).Perm()))
	}
	if f.Op == domain.FileModified && f.OldHash == f.NewHash {
		return nil
	}
	var a, b []byte
	var err error
	if f.Op != domain.FileAdded {
		if a, err = p.read(f.OldHash); err != nil {
			return err
		}
	}
	if f.Op != domain.FileDeleted {
		if b, err = p.read(f.NewHash); err != nil {
			return err
		}
	}
	if f.Op == domain.FileRenamed {
		// Two files: the old one goes, the new one comes.
		p.text(old, "", a, nil, false, true)
		p.text("", f.Path, nil, b, true, false)
		return nil
	}
	p.text(old, f.Path, a, b, f.Op == domain.FileAdded, f.Op == domain.FileDeleted)
	return nil
}

// text writes the diff of one file from a to b; an absent side has no
// name.
func (p *patcher) text(oldName, newName string, a, b []byte, added, deleted bool) {
	from, to := "/dev/null", "/dev/null"
	if !added {
		from = patchName("a/", oldName)
	}
	if !deleted {
		to = patchName("b/", newName)
	}
	name := newName
	if deleted {
		name = oldName
	}
	if IsBinary(a) || IsBinary(b) {
		fmt.Fprintf(&p.out, "# Binary files %s and %s differ\n", from, to)
		return
	}
	la, lb := SplitLines(a), SplitLines(b)
	if len(la)+len(lb) > p.maxLines {
		p.note(name, fmt.Sprintf("large file changed (old %d lines, new %d lines)", len(la), len(lb)))
		return
	}
	if !added && !deleted {
		if how, ok := lineEndingsOnly(a, b); ok {
			p.note(name, "line endings changed ("+how+")")
			return
		}
	}
	fmt.Fprintf(&p.out, "--- %s\n+++ %s\n", from, to)
	WriteHunks(&p.out, la, lb)
}

// lineEndingsOnly reports whether a and b differ only in their line breaks,
// and which way: CRLF→LF, LF→CRLF, or mixed.
func lineEndingsOnly(a, b []byte) (string, bool) {
	if bytes.Equal(a, b) || !bytes.Equal(lf(a), lf(b)) {
		return "", false
	}
	ca, cb := bytes.Count(a, []byte("\r\n")), bytes.Count(b, []byte("\r\n"))
	switch {
	case cb == 0:
		return "CRLF→LF", true
	case ca == 0:
		return "LF→CRLF", true
	}
	return "mixed", true
}

func lf(data []byte) []byte { return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")) }

// note writes a line about a file that its diff cannot show.
func (p *patcher) note(path, what string) {
	fmt.Fprintf(&p.out, "# %s: %s\n", oneLine(path), what)
}

// read is the content kept for hash, checked against it.
func (p *patcher) read(hash string) ([]byte, error) {
	if p.blobs == nil {
		return nil, fmt.Errorf("no blob store")
	}
	r, err := p.blobs.Open(hash)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// patchName is a path as a patch header names it: prefixed with a/ or b/,
// and in double quotes, with C escapes, when it holds a quote, a backslash
// or a control character, the way git writes such names and git apply
// reads them. Other bytes, UTF-8 included, are written as they are.
func patchName(prefix, path string) string {
	name := prefix + path
	if !strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '"' || r == '\\' }) {
		return name
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(name); i++ {
		switch c := name[i]; c {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, `\%03o`, c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// oneLine keeps a note on its line: a line break in a file name would start
// a line the tools read as part of the patch.
func oneLine(s string) string {
	return strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(s)
}
