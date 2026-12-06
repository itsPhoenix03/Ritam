package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
)

func task(id string, created time.Time) *domain.Task {
	return &domain.Task{ID: domain.TaskID(id), CreatedAt: created}
}

func TestSessionsAreKeyedByTaskAndAgent(t *testing.T) {
	r, err := OpenSessionRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	t1 := task("TASK-001", time.Now())
	wd := t.TempDir()

	opus := NewSession(SessionKeyFor(t1, "opus"), domain.AgentKindClaudeCode, "id-opus", wd, "opus")
	scout := NewSession(SessionKeyFor(t1, "scout"), domain.AgentKindClaudeCode, "id-scout", wd, "sonnet")
	if err := r.Save(opus); err != nil {
		t.Fatal(err)
	}
	if err := r.Save(scout); err != nil {
		t.Fatal(err)
	}

	got, ok := r.Get(SessionKeyFor(t1, "opus"))
	if !ok || got.ID != "id-opus" {
		t.Fatalf("opus resolved to %+v (ok=%v)", got, ok)
	}
	got, ok = r.Get(SessionKeyFor(t1, "scout"))
	if !ok || got.ID != "id-scout" {
		t.Fatalf("two agents on the same CLI must not share a session, scout got %+v", got)
	}
}

// TestARestartedTaskNumberDoesNotResumeAnOldSession is the reason the key
// carries the task's creation time. Task ids restart at TASK-001 on every
// launch, so keying by id alone would hand a brand-new task an old task's
// conversation.
func TestARestartedTaskNumberDoesNotResumeAnOldSession(t *testing.T) {
	r, _ := OpenSessionRegistry("")
	old := task("TASK-001", time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC))
	fresh := task("TASK-001", time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC))

	_ = r.Save(NewSession(SessionKeyFor(old, "opus"), domain.AgentKindClaudeCode, "old-id", "", ""))
	if s, ok := r.Get(SessionKeyFor(fresh, "opus")); ok {
		t.Fatalf("a new TASK-001 resolved to the old task's session %q", s.ID)
	}
}

func TestRegistrySurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ritam", "sessions.json")
	t1 := task("TASK-001", time.Now())

	r, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	wd := t.TempDir()
	s := NewSession(SessionKeyFor(t1, "codex"), domain.AgentKindCodex, "thread-1", wd, "")
	s.Turns = 3
	if err := r.Save(s); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reopened.Get(SessionKeyFor(t1, "codex"))
	if !ok || got.ID != "thread-1" || got.Turns != 3 || got.WorkingDir != wd {
		t.Fatalf("after reopening: %+v (ok=%v)", got, ok)
	}
}

// TestSaveIsAtomic checks a save never leaves a half-written file behind: the
// registry is written to a temporary file and renamed into place.
func TestSaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	r, _ := OpenSessionRegistry(path)
	for i := 0; i < 20; i++ {
		_ = r.Save(NewSession(SessionKeyFor(task("TASK-001", time.Now()), domain.AgentID("a")), domain.AgentKindCodex, "x", "", ""))
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "sessions.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("expected only sessions.json, found %v", names)
	}
}

func TestReplaceKeepsTheOldIDInHistory(t *testing.T) {
	r, _ := OpenSessionRegistry("")
	key := SessionKeyFor(task("TASK-001", time.Now()), "opus")
	s := NewSession(key, domain.AgentKindClaudeCode, "first", "", "")
	_ = r.Save(s)

	s.Replace("second", SessionRebuilt)
	_ = r.Save(s)

	got, _ := r.Get(key)
	if got.ID != "second" || got.State != SessionRebuilt {
		t.Fatalf("got %+v", got)
	}
	if len(got.Previous) != 1 || got.Previous[0] != "first" {
		t.Errorf("the replaced id must stay in history, got %v", got.Previous)
	}
}

// TestAnEmptyOrCorruptRegistryIsKeptAsideAndStartsEmpty: an empty file (what
// a power cut mid-write can leave) or a corrupt one does not stop start-up.
// It is kept for a human to read, the registry starts empty, and the warning
// says where the file went.
func TestAnEmptyOrCorruptRegistryIsKeptAsideAndStartsEmpty(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "corrupt": "{not json"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sessions.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := OpenSessionRegistry(path)
			if err != nil {
				t.Fatalf("an unreadable registry must not stop start-up: %v", err)
			}
			kept, _ := filepath.Glob(path + ".bad-*")
			if len(kept) != 1 {
				t.Fatalf("the unreadable file must be kept aside: %v", kept)
			}
			if data, _ := os.ReadFile(kept[0]); string(data) != content {
				t.Errorf("the kept file is the unreadable one, unchanged: %q", data)
			}
			if w := r.Recovered(); !strings.Contains(w, kept[0]) {
				t.Errorf("the warning names where the file was kept: %q", w)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the registry starts with no file: %v", err)
			}

			key := SessionKeyFor(task("TASK-001", time.Now()), domain.AgentID("a"))
			if err := r.Save(NewSession(key, domain.AgentKindCodex, "x", "", "")); err != nil {
				t.Fatal(err)
			}
			again, err := OpenSessionRegistry(path)
			if err != nil || again.Recovered() != "" {
				t.Fatalf("the new registry reads back cleanly: %v %q", err, again.Recovered())
			}
			if _, ok := again.Get(key); !ok {
				t.Error("what is saved after recovery is kept")
			}
		})
	}
}

// TestCheckSessionsFileWarnsOnlyAboutAnUnreadableFile: start-up's check is
// quiet for a good file or none, and keeps a bad one aside.
func TestCheckSessionsFileWarnsOnlyAboutAnUnreadableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	if msg, err := CheckSessionsFile(path); msg != "" || err != nil {
		t.Errorf("no file, nothing to say: %q %v", msg, err)
	}
	_ = os.WriteFile(path, []byte("[]"), 0o600)
	if msg, err := CheckSessionsFile(path); msg != "" || err != nil {
		t.Errorf("a good file, nothing to say: %q %v", msg, err)
	}
	_ = os.WriteFile(path, nil, 0o600)
	if msg, err := CheckSessionsFile(path); msg == "" || err != nil {
		t.Errorf("an empty file is reported: %q %v", msg, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("and kept aside: %v", err)
	}
}

// TestASessionIDThatIsNotAnIDIsNeverResumed: sessions.json travels with the
// project; its ids reach the CLI's command line.
func TestASessionIDThatIsNotAnIDIsNeverResumed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	const at = "2026-12-01T10:00:00Z"
	data := `[
 {"key":"TASK-001|` + at + `|codex-1","kind":"codex","id":"--dangerously-bypass-approvals-and-sandbox","state":"active"},
 {"key":"TASK-001|` + at + `|opus-1","kind":"claude-code","id":"x\" & calc & rem \"","state":"active"},
 {"key":"TASK-001|` + at + `|opus-2","kind":"claude-code","id":"3f2c7b9e-1d4a-4c1e-9b2a-0f6d5e4c3b2a","state":"active"}]`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"codex-1", "opus-1"} {
		if s, ok := r.Get(SessionKey("TASK-001|" + at + "|" + agent)); ok {
			t.Errorf("%s: a session id a CLI could read as an option or shell syntax was loaded: %q", agent, s.ID)
		}
	}
	if _, ok := r.Get(SessionKey("TASK-001|" + at + "|opus-2")); !ok {
		t.Error("a well-formed session must still load")
	}
	if r.Recovered() == "" {
		t.Error("the human must be told that entries were dropped")
	}
}

func writeSessions(t *testing.T, path string, list []Session) {
	t.Helper()
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSaveRefusesAnInvalidSessionID: a CLI that reports a strange id must
// get it neither into the file nor onto the next turn's command line; nor
// does Save keep a kind or a folder the next start would drop.
func TestSaveRefusesAnInvalidSessionID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	r, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	key := SessionKeyFor(task("TASK-001", time.Now()), "codex")
	good := NewSession(key, domain.AgentKindCodex, "thread-1", "", "")
	if err := r.Save(good); err != nil {
		t.Fatal(err)
	}
	bad := good
	bad.Replace("--dangerously-bypass-approvals-and-sandbox", SessionRebuilt)
	if err := r.Save(bad); err == nil {
		t.Error("an option-like session id must be refused")
	}
	if got, _ := r.Get(key); got.ID != "thread-1" {
		t.Errorf("the refused id replaced the recorded one: %q", got.ID)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "dangerously") {
		t.Errorf("the refused id reached the file: %s", data)
	}
	for _, s := range []Session{
		NewSession(key, "gemini", "thread-2", "", ""),
		NewSession(key, domain.AgentKindCodex, "thread-2", filepath.Join("rel", "dir"), ""),
	} {
		if err := r.Save(s); err == nil {
			t.Errorf("Save must refuse kind %q in folder %q", s.Kind, s.WorkingDir)
		}
	}
	if got, _ := r.Get(key); got.ID != "thread-1" {
		t.Errorf("a refused entry replaced the recorded one: %+v", got)
	}
}

// TestARelativeWorkingDirIsDropped: a session's folder becomes the CLI's
// working folder, and a relative one would be read from wherever ritam
// runs, which ResumableIn cannot hold to the workspace. An unknown kind is
// dropped too.
func TestARelativeWorkingDirIsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	abs := t.TempDir()
	writeSessions(t, path, []Session{
		{Key: "up", Kind: domain.AgentKindCodex, ID: "t1", WorkingDir: filepath.Join("..", "elsewhere")},
		{Key: "rooted", Kind: domain.AgentKindCodex, ID: "t2", WorkingDir: `\w`},
		{Key: "drive", Kind: domain.AgentKindCodex, ID: "t3", WorkingDir: `C:w`},
		{Key: "kind", Kind: "gemini", ID: "t4"},
		{Key: "fine", Kind: domain.AgentKindCodex, ID: "t5", WorkingDir: abs},
	})
	r, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []SessionKey{"up", "rooted", "drive", "kind"} {
		if s, ok := r.Get(key); ok {
			t.Errorf("%s must be dropped: %+v", key, s)
		}
	}
	if s, ok := r.Get("fine"); !ok || s.WorkingDir != abs {
		t.Errorf("an absolute folder is kept: %+v (ok=%v)", s, ok)
	}
	if w := r.Recovered(); !strings.Contains(w, "4 entries") || !strings.Contains(w, `"up"`) ||
		!strings.Contains(w, "and 1 more") {
		t.Errorf("the warning counts and names the dropped entries: %q", w)
	}
}

// TestAWellFormedSessionsFileLoadsUnchanged: a file ritam wrote loads whole,
// with nothing to say, and start-up's check leaves it as it is.
func TestAWellFormedSessionsFileLoadsUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	r, err := OpenSessionRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	t1 := task("TASK-001", time.Now())
	want := []Session{
		NewSession(SessionKeyFor(t1, "opus"), domain.AgentKindClaudeCode, NewSessionUUID(), dir, "opus"),
		NewSession(SessionKeyFor(t1, "codex"), domain.AgentKindCodex, "0199a213-81c0-7800-8aa1-bbab2a035a53", "", ""),
		NewSession(SessionKeyFor(t1, "mock"), domain.AgentKindMock, "mock:1", "", ""),
	}
	for _, s := range want {
		if err := r.Save(s); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := os.ReadFile(path)
	if msg, err := CheckSessionsFile(path); msg != "" || err != nil {
		t.Errorf("a good file, nothing to say: %q %v", msg, err)
	}
	again, err := OpenSessionRegistry(path)
	if err != nil || again.Recovered() != "" {
		t.Fatalf("the file reads back cleanly: %v %q", err, again.Recovered())
	}
	for _, s := range want {
		got, ok := again.Get(s.Key)
		if !ok || got.ID != s.ID || got.Kind != s.Kind || got.WorkingDir != s.WorkingDir || got.Model != s.Model {
			t.Errorf("%s: got %+v (ok=%v), want %+v", s.Key, got, ok, s)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("the check changed a good file")
	}
}

// TestADroppedEntryIsQuotedAndCutShort: the file may come from anywhere, so
// the warning quotes what it names, a little of each and only the first
// few, and the file stays where it is.
func TestADroppedEntryIsQuotedAndCutShort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	var list []Session
	for i := range 5 {
		list = append(list, Session{Key: SessionKey(fmt.Sprintf("k%d\x1b[31m", i)), Kind: domain.AgentKindCodex,
			ID: "-" + strings.Repeat("x", 10000)})
	}
	writeSessions(t, path, list)
	msg, err := CheckSessionsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "5 entries") || !strings.Contains(msg, "and 2 more") {
		t.Errorf("the warning counts the entries and lists a few: %q", msg)
	}
	if len(msg) > 1200 {
		t.Errorf("the warning must stay short, it is %d bytes", len(msg))
	}
	if strings.Contains(msg, "\x1b") {
		t.Errorf("a control character reached the warning raw: %q", msg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the file stays where it is: %v", err)
	}
}

func TestRunningTotalsAreChargedByHowFarTheyGrew(t *testing.T) {
	var s Session
	if got := s.CostSince(0.50); got != 0.50 {
		t.Errorf("first report: %v", got)
	}
	if got := s.CostSince(0.80); math.Abs(got-0.30) > 1e-9 {
		t.Errorf("second report should charge the growth, got %v", got)
	}
	// A total below the last one: the CLI is counting a new session.
	if got := s.CostSince(0.10); got != 0.10 {
		t.Errorf("a restarted total is all new, got %v", got)
	}
	in, cached, out := s.TokensSince(100, 40, 10)
	if in != 100 || cached != 40 || out != 10 {
		t.Errorf("first token report: %d %d %d", in, cached, out)
	}
	s.Replace("new-id", SessionRebuilt)
	if s.ReportedCostUSD != 0 || s.ReportedInputTokens != 0 || s.ReportedOutputTokens != 0 {
		t.Error("a replaced session starts its totals from zero")
	}
}
