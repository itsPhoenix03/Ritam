package verify

import (
	"fmt"
	"os"
	"strings"

	"ritam/internal/domain"
)

// results are what a parser read of a run's tests.
type results struct {
	passed, failed, skipped int
	// failures are the first domain.MaxTestFailures failed tests.
	failures []domain.TestFailure
	// found says the parser read any result at all: a run whose parser
	// found nothing proves nothing.
	found bool
	// err says why the results could not be read.
	err error
}

// fail counts one failed test, keeping it while there is room.
func (r *results) fail(f domain.TestFailure) {
	r.failed++
	if len(r.failures) < domain.MaxTestFailures {
		f.Output = domain.TrimFailureOutput(f.Output)
		r.failures = append(r.failures, f)
	}
}

// parser reads a run's results: from its standard output, line by line as
// it arrives, and from what the run left in the target once it ended.
type parser interface {
	// line is given each line of standard output, without its line end,
	// cut at maxParseLine.
	line(s string)
	// finish returns the results, reading what the run left under root.
	finish(root *os.Root) results
}

// maxParseLine is the longest line of output a parser reads; a longer one
// is cut there. A go test event that long holds a test's output, not its
// result.
const maxParseLine = 1 << 20

// newParser is the parser parse names (config.VerifyCommand.Parse), nil
// for none.
func newParser(parse string) (parser, error) {
	kind, glob, _ := strings.Cut(parse, ":")
	switch {
	case parse == "" || parse == "none":
		return nil, nil
	case parse == "go-test-json":
		return newGoTestParser(), nil
	case parse == "tap":
		return &tapParser{}, nil
	case kind == "junit":
		if !relativeGlob(glob) {
			return nil, fmt.Errorf("parse: %s: the glob must name files inside the root", parse)
		}
		return &junitParser{glob: glob}, nil
	}
	return nil, fmt.Errorf("parse: %q is not none, go-test-json, tap or junit:<glob>", parse)
}

// outputBuffer keeps the start of one test's output: one byte more than
// domain.MaxFailureOutput, so TrimFailureOutput can tell it was cut. The
// rest is dropped as it comes, so a test that prints without end is kept
// in bounded memory.
type outputBuffer struct{ b strings.Builder }

func (o *outputBuffer) add(s string) {
	if room := domain.MaxFailureOutput + 1 - o.b.Len(); len(s) > room {
		s = s[:max(room, 0)]
	}
	o.b.WriteString(s)
}

func (o *outputBuffer) String() string { return o.b.String() }
