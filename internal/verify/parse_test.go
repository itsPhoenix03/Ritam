package verify

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ritam/internal/domain"
)

// feed gives a parser text line by line and returns its results, read
// against root (nil for none).
func feed(t *testing.T, p parser, text string, root *os.Root) results {
	t.Helper()
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), maxParseLine)
	for sc.Scan() {
		p.line(sc.Text())
	}
	return p.finish(root)
}

// failureNamed is the failure called name in res, if there is one.
func failureNamed(res results, name, pkg string) (domain.TestFailure, bool) {
	for _, f := range res.failures {
		if f.Name == name && f.Package == pkg {
			return f, true
		}
	}
	return domain.TestFailure{}, false
}

// TestParseGoTestJSON reads a real `go test -json` run (testdata, made
// from a small module with a passing, a failing and a broken package):
// every test counted, subtests too, the failed ones with their output, and
// the package that did not build as a failure of its own with its build
// errors.
func TestParseGoTestJSON(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "gotest.json"))
	if err != nil {
		t.Fatal(err)
	}
	res := feed(t, newGoTestParser(), string(data), nil)
	if !res.found || res.err != nil {
		t.Fatalf("results read: found %v, err %v", res.found, res.err)
	}
	if res.passed != 6 || res.failed != 4 || res.skipped != 1 {
		t.Errorf("counts: %d passed, %d failed, %d skipped; want 6, 4, 1", res.passed, res.failed, res.skipped)
	}
	const bad, broken = "example.com/fixture/bad", "example.com/fixture/broken"
	for _, tc := range []struct{ name, pkg, output string }{
		{"TestDivide", bad, "7/2 = 3, want 4"},
		{"TestCases/broken", bad, "the broken case failed"},
		{"TestCases", bad, "--- FAIL: TestCases"},
		{"", broken, "undefined: undefinedName"},
	} {
		f, ok := failureNamed(res, tc.name, tc.pkg)
		if !ok || !strings.Contains(f.Output, tc.output) {
			t.Errorf("failure %q of %s with %q: %+v (found %v)", tc.name, tc.pkg, tc.output, f, ok)
		}
	}
	if f, _ := failureNamed(res, "TestDivide", bad); strings.Contains(f.Output, "about to fail") {
		t.Errorf("a failure holds another test's output: %q", f.Output)
	}
	if _, ok := failureNamed(res, "", bad); ok {
		t.Error("a package whose tests failed is not a failure of its own too")
	}
}

// TestParseGoTestJSONBounds: lines that are not events are skipped, a
// test's output is kept only up to its limit, and output that matches no
// event changes no count.
func TestParseGoTestJSONBounds(t *testing.T) {
	p := newGoTestParser()
	p.line("go: downloading something")
	p.line(`{"Action":"output","Package":"p","Test":"TestBig","Output":"` + strings.Repeat("y", 3000) + `\n"}`)
	p.line(`{"Action":"output","Package":"p","Test":"TestBig","Output":"more\n"}`)
	p.line(`{"Action":"fail","Package":"p","Test":"TestBig"}`)
	p.line(`{"Action":"pass","Package":"p"}`)
	p.line(`{not json`)
	res := p.finish(nil)
	if res.failed != 1 || res.passed != 0 || len(res.failures) != 1 {
		t.Fatalf("one failure, no pass: %+v", res)
	}
	out := res.failures[0].Output
	if len(out) > domain.MaxFailureOutput || !strings.HasSuffix(out, "(cut)") || strings.Contains(out, "more") {
		t.Errorf("the output is kept up to its limit and marked cut: %d bytes, ends %q", len(out), out[len(out)-20:])
	}

	q := newGoTestParser()
	q.line("PASS")
	q.line("ok  \tp\t0.1s")
	if res := q.finish(nil); res.found {
		t.Errorf("text that holds no event finds no result: %+v", res)
	}

	r := newGoTestParser()
	for i := range maxOpenTests + 10 {
		r.line(`{"Action":"output","Package":"p","Test":"T` + string(rune('a'+i%26)) + strings.Repeat("x", i/26) + `","Output":"o\n"}`)
	}
	if len(r.output) > maxOpenTests {
		t.Errorf("at most %d tests' output is held, got %d", maxOpenTests, len(r.output))
	}

	s := newGoTestParser()
	for range domain.MaxTestFailures + 5 {
		s.line(`{"Action":"fail","Package":"p","Test":"T"}`)
	}
	if res := s.finish(nil); res.failed != domain.MaxTestFailures+5 || len(res.failures) != domain.MaxTestFailures {
		t.Errorf("every failure counted, %d kept: %d, %d", domain.MaxTestFailures, res.failed, len(res.failures))
	}
}

// TestParseTAP: top-level ok and not ok lines are counted, a skip or a
// todo as skipped, the diagnostics under a failure kept with it, subtests
// left to their parent, and a bail-out or a plan not met is a failure.
func TestParseTAP(t *testing.T) {
	res := feed(t, &tapParser{}, strings.Join([]string{
		"TAP version 13",
		"1..6",
		"ok 1 - adds",
		"not ok 2 - divides",
		"  ---",
		"  message: 7/2 should be 4",
		"  ...",
		"ok 3 - later # SKIP not yet",
		"not ok 4 - flaky one # TODO fix it",
		"    # Subtest: nested",
		"    not ok 1 - inner",
		"ok 5 - nested",
		"# a comment",
		"ok 6",
	}, "\n"), nil)
	if !res.found || res.passed != 3 || res.failed != 1 || res.skipped != 2 {
		t.Errorf("counts: found %v, %d passed, %d failed, %d skipped; want 3, 1, 2", res.found, res.passed, res.failed, res.skipped)
	}
	if len(res.failures) != 1 || res.failures[0].Name != "divides" ||
		!strings.Contains(res.failures[0].Output, "7/2 should be 4") || strings.Contains(res.failures[0].Output, "inner") {
		t.Errorf("the failure with its diagnostics: %+v", res.failures)
	}

	short := feed(t, &tapParser{}, "1..3\nok 1\nok 2\n", nil)
	if short.failed != 1 || short.passed != 2 || !strings.Contains(short.failures[0].Output, "the plan was 3 tests, and 2 ran") {
		t.Errorf("a plan not met is a failure: %+v", short)
	}
	bail := feed(t, &tapParser{}, "1..2\nok 1\nBail out! the database is gone\n", nil)
	if bail.failed != 2 || bail.failures[0].Name != "Bail out!" || bail.failures[0].Output != "the database is gone" {
		t.Errorf("a bail-out is a failure, and so is the plan it left: %+v", bail)
	}
	if none := feed(t, &tapParser{}, "nothing here\nokay then\n", nil); none.found {
		t.Errorf("no TAP line, nothing found: %+v", none)
	}
	if empty := feed(t, &tapParser{}, "1..0 # skipped\n", nil); !empty.found || empty.failed != 0 {
		t.Errorf("an empty plan is found and passes: %+v", empty)
	}
}

// junitReport is a report with a passed, a failed, an errored and a
// skipped test case, in nested suites.
const junitReport = `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="outer">
    <testsuite name="calc">
      <testcase classname="calc.Add" name="adds"/>
      <testcase classname="calc.Div" name="divides">
        <failure message="expected 4" type="AssertionError">7/2 gave 3</failure>
      </testcase>
      <testcase classname="calc.Mul" name="multiplies">
        <error message="boom"/>
      </testcase>
      <testcase classname="calc.Pow" name="powers"><skipped/></testcase>
    </testsuite>
  </testsuite>
</testsuites>
`

// TestParseJUnit: each test case is counted, a failure or an error as
// failed with its message and text, a skipped one as skipped; every
// report the glob matches is read and no other file.
func TestParseJUnit(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("reports/unit.xml", junitReport)
	write("reports/deep/more.xml", `<testsuite><testcase name="also"/></testsuite>`)
	write("reports/notes.txt", `<testsuite><testcase name="not a report"><failure/></testcase></testsuite>`)
	write("other/unit.xml", `<testsuite><testcase name="elsewhere"><failure/></testcase></testsuite>`)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	res := (&junitParser{glob: "reports/**/*.xml"}).finish(root)
	if res.err != nil || !res.found || res.passed != 2 || res.failed != 2 || res.skipped != 1 {
		t.Fatalf("counts: %+v; want 2 passed, 2 failed, 1 skipped", res)
	}
	div, ok := failureNamed(res, "divides", "calc.Div")
	if !ok || !strings.Contains(div.Output, "expected 4") || !strings.Contains(div.Output, "7/2 gave 3") {
		t.Errorf("the failure's message and text: %+v", div)
	}
	if mul, ok := failureNamed(res, "multiplies", "calc.Mul"); !ok || !strings.Contains(mul.Output, "error: boom") {
		t.Errorf("an error is a failure: %+v", mul)
	}

	none := (&junitParser{glob: "missing/*.xml"}).finish(root)
	if none.err == nil || !strings.Contains(none.err.Error(), "no report file matched") || none.found {
		t.Errorf("no report is no result: %+v", none)
	}
	write("broken/bad.xml", "<testsuite><testcase name=")
	if bad := (&junitParser{glob: "broken/*.xml"}).finish(root); bad.err == nil {
		t.Errorf("a report that is not XML is an error: %+v", bad)
	}
}

// TestParseJUnitStaysInsideTheRoot: a glob that leaves the root reads
// nothing, a link to a report outside is not followed, a report past its
// size limit is refused unread, and an external entity is never fetched.
func TestParseJUnitStaysInsideTheRoot(t *testing.T) {
	base := t.TempDir()
	dir, outside := filepath.Join(base, "ws"), filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(dir, "reports"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret.xml")
	if err := os.WriteFile(secret, []byte(`<testsuite><testcase name="from outside"/></testsuite>`), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for _, glob := range []string{"../outside/*.xml", "/outside/*.xml", "reports/../../outside/*.xml"} {
		if _, err := newParser("junit:" + glob); err == nil {
			t.Errorf("junit:%s is refused", glob)
		}
		res := (&junitParser{glob: glob}).finish(root)
		if res.err == nil || !strings.Contains(res.err.Error(), "names files outside the root") || res.found || res.passed != 0 {
			t.Errorf("junit:%s reads nothing: %+v", glob, res)
		}
	}

	if err := os.Symlink(secret, filepath.Join(dir, "reports", "linked.xml")); err == nil {
		res := (&junitParser{glob: "reports/*.xml"}).finish(root)
		if res.found || res.passed != 0 {
			t.Errorf("a link to a report outside is not read: %+v", res)
		}
	} else {
		t.Logf("no symbolic links here (%v); the link case is not run", err)
	}

	defer func(n int64) { maxJUnitFile = n }(maxJUnitFile)
	maxJUnitFile = 100
	big := filepath.Join(dir, "reports", "big.xml")
	if err := os.WriteFile(big, []byte("<testsuite>"+strings.Repeat(`<testcase name="x"/>`, 20)+"</testsuite>"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := (&junitParser{glob: "reports/big.xml"}).finish(root)
	if res.err == nil || !strings.Contains(res.err.Error(), "more than the 100 a report may") || res.passed != 0 {
		t.Errorf("a report past its limit is refused unread: %+v", res)
	}
	maxJUnitFile = 16 << 20
	if _, err := readJUnit(root, "reports", &results{}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("only a regular file is read as a report: %v", err)
	}

	xxe := filepath.Join(dir, "reports", "xxe.xml")
	if err := os.WriteFile(xxe, []byte(`<?xml version="1.0"?>
<!DOCTYPE testsuite [<!ENTITY leak SYSTEM "file:///`+filepath.ToSlash(secret)+`">]>
<testsuite><testcase name="&leak;"/></testsuite>`), 0o600); err != nil {
		t.Fatal(err)
	}
	res = (&junitParser{glob: "reports/xxe.xml"}).finish(root)
	if res.err == nil || res.found {
		t.Errorf("an external entity is an error, never fetched: %+v", res)
	}
	for _, f := range res.failures {
		if strings.Contains(f.Name+f.Output, "from outside") {
			t.Errorf("the entity's file was read: %+v", f)
		}
	}

	defer func(n int) { maxJUnitFiles = n }(maxJUnitFiles)
	maxJUnitFiles = 1
	for _, n := range []string{"a.xml", "b.xml"} {
		if err := os.WriteFile(filepath.Join(dir, "reports", "many-"+n), []byte("<testsuite/>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if res := (&junitParser{glob: "reports/many-*.xml"}).finish(root); res.err == nil || !strings.Contains(res.err.Error(), "more than 1 report files") {
		t.Errorf("too many reports is an error: %+v", res)
	}
}

// lineRecorder is a parser that keeps the lines it is given.
type lineRecorder struct{ lines []string }

func (l *lineRecorder) line(s string)           { l.lines = append(l.lines, s) }
func (l *lineRecorder) finish(*os.Root) results { return results{} }

// TestTheOutputIsReadInBoundedPieces: a line longer than a parser reads
// reaches it cut, standard error never reaches it, and a failed test's
// output is held only up to what a failure keeps of it.
func TestTheOutputIsReadInBoundedPieces(t *testing.T) {
	rec := &lineRecorder{}
	s := newSink(nil, rec, false)
	chunk := []byte(strings.Repeat("x", 64<<10))
	for range 40 {
		if _, err := s.stdout().Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.stdout().Write([]byte("\nshort\nend")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.stderr().Write([]byte("from stderr\n")); err != nil {
		t.Fatal(err)
	}
	s.flush()
	if len(rec.lines) != 3 || len(rec.lines[0]) != maxParseLine || rec.lines[1] != "short" || rec.lines[2] != "end" {
		t.Errorf("got %d lines, the first %d bytes", len(rec.lines), len(rec.lines[0]))
	}

	var b outputBuffer
	for range 100 {
		b.add(strings.Repeat("y", 100))
	}
	if n := len(b.String()); n != domain.MaxFailureOutput+1 {
		t.Errorf("a failure's output is held up to %d bytes, one past what is kept, to know it was cut: %d",
			domain.MaxFailureOutput+1, n)
	}
}
