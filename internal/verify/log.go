package verify

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"sync"

	"ritam/internal/textutil"
)

// DefaultMaxLogBytes is how large a run's log file may grow, all its
// attempts together, when Options does not say.
const DefaultMaxLogBytes = 16 << 20

// logOverhead is the room kept in each attempt's share of the log for the
// lines the runner writes itself: the attempt's heading and the mark where
// its output was cut.
const logOverhead = 512

// runLog is a run's log file. Each attempt may write its share of the
// size limit; what comes past it is dropped, and the log says where. The
// file is the runner's: what the command prints is written to it, never
// read back from it.
type runLog struct {
	f    *os.File
	path string
	// left is what the attempt may still write; cut says some of its
	// output was dropped, and any attempt's was (cutAny).
	left   int64
	cut    bool
	cutAny bool
	// midLine says the last line written has no end yet, so that the
	// runner's own lines start on a line of their own.
	midLine bool
	err     error
}

// write writes what the attempt's share still allows.
func (l *runLog) write(p []byte) {
	if l == nil || l.err != nil {
		return
	}
	if int64(len(p)) > l.left {
		p, l.cut, l.cutAny = p[:max(l.left, 0)], true, true
	}
	if len(p) == 0 {
		return
	}
	n, err := l.f.Write(p)
	l.left -= int64(n)
	if n > 0 {
		l.midLine = p[n-1] != '\n'
	}
	if err != nil {
		l.err = err
	}
}

// note writes one line of the runner's own, outside the attempt's share.
func (l *runLog) note(format string, a ...any) {
	if l == nil || l.err != nil {
		return
	}
	start := "=== ritam: "
	if l.midLine {
		start = "\n" + start
	}
	if _, err := fmt.Fprintf(l.f, start+format+"\n", a...); err != nil {
		l.err = err
	}
	l.midLine = false
}

// begin starts an attempt with share bytes of output to write.
func (l *runLog) begin(share int64, format string, a ...any) {
	if l == nil {
		return
	}
	l.left, l.cut = share, false
	l.note(format, a...)
}

// end closes an attempt, saying where its output was cut if it was.
func (l *runLog) end(share int64) {
	if l != nil && l.cut {
		l.note("the output past %d bytes was left out of this log", share)
	}
}

func (l *runLog) close() {
	if l != nil {
		if err := l.f.Close(); err != nil && l.err == nil {
			l.err = err
		}
	}
}

// sink takes one attempt's two output streams. Each goes to the log as it
// comes, and line by line to the condensers and, for standard output, the
// parser. A line longer than maxParseLine is cut there; the rest of it is
// still logged.
type sink struct {
	mu     sync.Mutex
	log    *runLog
	parser parser
	// goTest shows a go test event line as the text go test would have
	// printed, so the condensed output reads as go test's own.
	goTest     bool
	condensers []*textutil.Condenser
	out, err   lines
}

// lines splits one stream into lines.
type lines struct {
	partial []byte
	stdout  bool
}

func newSink(log *runLog, p parser, goTest bool, condensers ...*textutil.Condenser) *sink {
	s := &sink{log: log, parser: p, goTest: goTest, condensers: condensers}
	s.out.stdout = true
	return s
}

// streamWriter is one of a sink's streams as a writer.
type streamWriter struct {
	s *sink
	l *lines
}

func (w streamWriter) Write(p []byte) (int, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	w.s.log.write(p)
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.l.buffer(p)
			break
		}
		w.l.buffer(p[:i])
		w.s.line(w.l.stdout, string(w.l.partial))
		w.l.partial = w.l.partial[:0]
		p = p[i+1:]
	}
	return n, nil
}

func (l *lines) buffer(p []byte) {
	if room := maxParseLine - len(l.partial); len(p) > room {
		p = p[:max(room, 0)]
	}
	l.partial = append(l.partial, p...)
}

func (s *sink) stdout() streamWriter { return streamWriter{s, &s.out} }
func (s *sink) stderr() streamWriter { return streamWriter{s, &s.err} }

// line hands one line on.
func (s *sink) line(stdout bool, line string) {
	line = strings.TrimSuffix(line, "\r")
	if stdout && s.parser != nil {
		s.parser.line(line)
	}
	if stdout && s.goTest {
		text := goTestText(line)
		if text == "" {
			return
		}
		for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			s.condense(l)
		}
		return
	}
	s.condense(line)
}

func (s *sink) condense(line string) {
	for _, c := range s.condensers {
		c.Line(line)
	}
}

// flush hands on the last lines of both streams, those with no line end.
func (s *sink) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range []*lines{&s.out, &s.err} {
		if len(l.partial) > 0 {
			s.line(l.stdout, string(l.partial))
			l.partial = l.partial[:0]
		}
	}
}
