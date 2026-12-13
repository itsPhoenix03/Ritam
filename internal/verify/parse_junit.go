package verify

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"ritam/internal/domain"
)

// The bounds of the report files a junit parser reads. They are written by
// the run, which runs code agents can change, so each is read only inside
// the target and only so far. They are variables so that a test can reach
// them without writing megabytes.
var (
	maxJUnitFiles       = 200
	maxJUnitFile  int64 = 16 << 20
	maxJUnitTotal int64 = 64 << 20
	// maxJUnitWalk bounds how many entries the search for report files
	// looks at.
	maxJUnitWalk = 100000
)

// junitParser reads the JUnit XML reports a run left: every regular file
// under the root whose path matches glob, opened through the root so that
// nothing outside it is read, links never followed. Each <testcase> is a
// test: failed with a <failure> or <error> in it, skipped with a
// <skipped>, passed otherwise. encoding/xml reads no DTD and fetches no
// external entity, so a report cannot make the parser read anything else.
type junitParser struct {
	glob string
}

func (*junitParser) line(string) {}

func (p *junitParser) finish(root *os.Root) results {
	var res results
	files, err := p.reports(root)
	if err != nil {
		res.err = err
		return res
	}
	if len(files) == 0 {
		res.err = fmt.Errorf("no report file matched junit:%s", p.glob)
		return res
	}
	var total int64
	for _, rel := range files {
		n, err := readJUnit(root, rel, &res)
		total += n
		if err == nil && total > maxJUnitTotal {
			err = fmt.Errorf("the report files hold more than %d bytes in all", maxJUnitTotal)
		}
		if err != nil {
			res.err = fmt.Errorf("report %s: %w", rel, err)
			return res
		}
	}
	res.found = true
	return res
}

// reports lists the regular files under root that match the glob, looking
// only in the folder the glob's matches lie in. A glob that could name a
// file outside the root reads nothing.
func (p *junitParser) reports(root *os.Root) ([]string, error) {
	if !relativeGlob(p.glob) {
		return nil, fmt.Errorf("junit:%s names files outside the root", p.glob)
	}
	var files []string
	seen := 0
	err := fsWalk(root, globFolder(p.glob), func(rel string, regular bool) error {
		if seen++; seen > maxJUnitWalk {
			return fmt.Errorf("more than %d entries to look through for junit:%s", maxJUnitWalk, p.glob)
		}
		if !regular || !matchGlob(p.glob, rel) {
			return nil
		}
		if len(files) == maxJUnitFiles {
			return fmt.Errorf("more than %d report files match junit:%s", maxJUnitFiles, p.glob)
		}
		files = append(files, rel)
		return nil
	})
	return files, err
}

// readJUnit reads the report rel into res and says how many bytes it read.
// A report larger than maxJUnitFile is refused unread.
func readJUnit(root *os.Root, rel string, res *results) (int64, error) {
	f, err := root.Open(rel)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("it is not a regular file")
	}
	if info.Size() > maxJUnitFile {
		return 0, fmt.Errorf("it holds %d bytes, more than the %d a report may", info.Size(), maxJUnitFile)
	}
	counted := &countingReader{r: io.LimitReader(f, maxJUnitFile+1)}
	dec := xml.NewDecoder(counted)
	var tc *junitCase
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return counted.n, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "testcase":
				tc = &junitCase{name: attr(t, "name"), class: attr(t, "classname")}
			case "failure", "error":
				if tc != nil {
					tc.failed = true
					tc.text = t.Name.Local
					tc.out.add(strings.TrimSpace(t.Name.Local+": "+attr(t, "message")) + "\n")
				}
			case "skipped":
				if tc != nil {
					tc.skipped = true
				}
			}
		case xml.CharData:
			if tc != nil && tc.text != "" {
				tc.out.add(string(t))
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "failure", "error":
				if tc != nil {
					tc.text = ""
				}
			case "testcase":
				if tc != nil {
					tc.count(res)
				}
				tc = nil
			}
		}
	}
	if counted.n > maxJUnitFile {
		return counted.n, fmt.Errorf("it grew past %d bytes while it was read", maxJUnitFile)
	}
	return counted.n, nil
}

// junitCase is one <testcase> being read.
type junitCase struct {
	name, class     string
	failed, skipped bool
	// text is the element whose text is being kept as output.
	text string
	out  outputBuffer
}

func (c *junitCase) count(res *results) {
	switch {
	case c.failed:
		name := c.name
		if name == "" {
			name = "(unnamed test case)"
		}
		res.fail(domain.TestFailure{Name: name, Package: c.class, Output: c.out.String()})
	case c.skipped:
		res.skipped++
	default:
		res.passed++
	}
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// countingReader counts what is read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
