package verify

import "testing"

func TestWatchesMatchesTheCommandsPaths(t *testing.T) {
	if Watches(nil) != nil || Watches([]string{}) != nil {
		t.Fatal("a command with no paths verifies every change: no filter")
	}
	globs := []string{"**/*.go", "go.mod"}
	w := Watches(globs)
	globs[0] = "nothing"
	for rel, want := range map[string]bool{
		"main.go": true, "internal/a/b.go": true, "go.mod": true, "README.md": false, "docs/go.mod": false,
	} {
		if got := w(rel); got != want {
			t.Errorf("%s: %v, want %v", rel, got, want)
		}
	}
	if Watches([]string{"../**"})("../x.go") {
		t.Error("a glob outside the workspace matches nothing")
	}
}
