package verify

import (
	"encoding/json"
	"os"
	"strings"

	"ritam/internal/domain"
)

// goTestEvent is one line of `go test -json` (cmd/test2json's TestEvent),
// with the fields read here.
type goTestEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
	// ImportPath names the build a build-output event belongs to, and
	// FailedBuild the build that failed when a package's fail event is
	// for a build.
	ImportPath  string
	FailedBuild string
}

// decodeGoTest reads line as a go test event; false when it is not one.
func decodeGoTest(line string) (goTestEvent, bool) {
	var ev goTestEvent
	if !strings.HasPrefix(strings.TrimSpace(line), "{") || json.Unmarshal([]byte(line), &ev) != nil || ev.Action == "" {
		return goTestEvent{}, false
	}
	return ev, true
}

// goTestText is what go test without -json would have printed for line:
// an event's output, nothing for an event without any, and any other line
// as it is.
func goTestText(line string) string {
	ev, ok := decodeGoTest(line)
	if !ok {
		return line + "\n"
	}
	return ev.Output
}

// maxOpenTests is how many tests' or packages' output is held at once;
// past it, the output of more is not kept, though they are still counted.
const maxOpenTests = 1024

// testKey names a test of a package, or the package itself with no test.
type testKey struct{ pkg, test string }

// goTestParser reads `go test -json`: each test's output is held until it
// passes, is skipped or fails, and each result is counted. Every test is
// counted, subtests too, as go test reports them. A package that failed
// with no failed test of its own (it did not build, its TestMain failed, a
// test panicked before it could report) counts as a failure of its own.
type goTestParser struct {
	res      results
	output   map[testKey]*outputBuffer
	builds   map[string]*outputBuffer // build output, by import path
	failedIn map[string]bool          // the packages with a failed test
}

func newGoTestParser() *goTestParser {
	return &goTestParser{output: map[testKey]*outputBuffer{}, builds: map[string]*outputBuffer{},
		failedIn: map[string]bool{}}
}

func (p *goTestParser) line(s string) {
	ev, ok := decodeGoTest(s)
	if !ok {
		return
	}
	p.res.found = true
	key := testKey{ev.Package, ev.Test}
	switch ev.Action {
	case "output":
		if b := hold(p.output, key, len(p.output)+len(p.builds)); b != nil {
			b.add(ev.Output)
		}
	case "build-output":
		if b := hold(p.builds, ev.ImportPath, len(p.output)+len(p.builds)); b != nil {
			b.add(ev.Output)
		}
	case "pass":
		if ev.Test != "" {
			p.res.passed++
		}
		delete(p.output, key)
	case "skip":
		if ev.Test != "" {
			p.res.skipped++
		}
		delete(p.output, key)
	case "fail":
		out := text(p.output[key])
		delete(p.output, key)
		switch {
		case ev.Test != "":
			p.failedIn[ev.Package] = true
			p.res.fail(domain.TestFailure{Name: ev.Test, Package: ev.Package, Output: out})
		case !p.failedIn[ev.Package]:
			if ev.FailedBuild != "" {
				out = text(p.builds[ev.FailedBuild]) + out
				delete(p.builds, ev.FailedBuild)
			}
			p.res.fail(domain.TestFailure{Package: ev.Package, Output: out})
		}
	}
}

func (p *goTestParser) finish(*os.Root) results { return p.res }

// hold is m's buffer for k, made when there is room for one more: open is
// how many are held in all.
func hold[K comparable](m map[K]*outputBuffer, k K, open int) *outputBuffer {
	if b, ok := m[k]; ok {
		return b
	}
	if open >= maxOpenTests {
		return nil
	}
	b := &outputBuffer{}
	m[k] = b
	return b
}

// text is what b holds, "" for none.
func text(b *outputBuffer) string {
	if b == nil {
		return ""
	}
	return b.String()
}
