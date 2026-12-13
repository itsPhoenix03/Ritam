package verify

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"ritam/internal/domain"
)

// tapResult is a TAP test line: "ok" or "not ok", an optional number, an
// optional description and an optional directive after "#".
var tapResult = regexp.MustCompile(`^(not ok|ok)\b\s*(\d*)\s*(?:-\s*)?([^#]*?)\s*(?:#\s*(.*))?$`)

// tapPlan is the plan line, "1..N", with an optional reason after "#".
var tapPlan = regexp.MustCompile(`^1\.\.(\d+)\s*(?:#.*)?$`)

// tapParser reads the Test Anything Protocol: each top-level "ok" and
// "not ok" line is a test, "# SKIP" makes one skipped and "# TODO" one
// that is not expected to pass yet, counted as skipped whatever it did.
// Subtests, indented under their parent, are not counted: the parent's
// line says how they went. The lines indented under a failed test, its
// diagnostics, are kept as its output. "Bail out!" is a failure, and so is
// a plan the tests did not meet.
type tapParser struct {
	res     results
	plan    int
	planned bool
	tests   int
	// last is the failure whose diagnostics are being read, nil when the
	// last test passed; lastOut gathers them.
	last    *domain.TestFailure
	lastOut outputBuffer
}

func (p *tapParser) line(s string) {
	s = strings.TrimRight(s, "\r")
	if s != "" && (s[0] == ' ' || s[0] == '\t') {
		if p.last != nil {
			p.lastOut.add(s + "\n")
		}
		return
	}
	if strings.HasPrefix(s, "#") && p.last != nil {
		p.lastOut.add(s + "\n")
		return
	}
	switch m := tapResult.FindStringSubmatch(s); {
	case m != nil:
		p.flush()
		p.res.found = true
		p.tests++
		directive := strings.ToUpper(m[4])
		name := strings.TrimSpace(m[3])
		if name == "" {
			name = "test " + m[2]
		}
		switch {
		case strings.HasPrefix(directive, "SKIP") || strings.HasPrefix(directive, "TODO"):
			p.res.skipped++
		case m[1] == "ok":
			p.res.passed++
		default:
			p.last = &domain.TestFailure{Name: name}
		}
	case strings.HasPrefix(s, "Bail out!"):
		p.flush()
		p.res.found = true
		p.res.fail(domain.TestFailure{Name: "Bail out!", Output: strings.TrimSpace(strings.TrimPrefix(s, "Bail out!"))})
	default:
		if m := tapPlan.FindStringSubmatch(s); m != nil && !p.planned {
			p.flush()
			p.res.found = true
			p.planned = true
			p.plan, _ = strconv.Atoi(m[1])
		}
	}
}

// flush counts the failure whose diagnostics were being read.
func (p *tapParser) flush() {
	if p.last != nil {
		p.last.Output = p.lastOut.String()
		p.res.fail(*p.last)
		p.last, p.lastOut = nil, outputBuffer{}
	}
}

func (p *tapParser) finish(*os.Root) results {
	p.flush()
	if p.planned && p.tests != p.plan {
		p.res.fail(domain.TestFailure{Name: "plan", Output: fmt.Sprintf("the plan was %d tests, and %d ran", p.plan, p.tests)})
	}
	return p.res
}
