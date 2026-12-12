package layout

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"ritam/internal/brand"
)

// TestHomeFromReadsTheEnvironmentItIsGiven: the app home of another
// process is worked out from that process's environment, the way
// ResolveHome works out this one's, and nothing is created.
func TestHomeFromReadsTheEnvironmentItIsGiven(t *testing.T) {
	base := t.TempDir()
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	home := func() (string, error) { return filepath.Join(base, "user"), nil }

	env[brand.HomeEnv()] = filepath.Join(base, "moved")
	env["LOCALAPPDATA"] = filepath.Join(base, "local")
	if got, err := HomeFrom(getenv, home); err != nil || got != filepath.Join(base, "moved") {
		t.Errorf("the home variable wins: %q, %v", got, err)
	}

	delete(env, brand.HomeEnv())
	want := filepath.Join(base, "user", brand.HiddenDir())
	if runtime.GOOS == "windows" {
		want = filepath.Join(base, "local", brand.Name)
	}
	if got, err := HomeFrom(getenv, home); err != nil || got != want {
		t.Errorf("without it, the platform's place: %q, %v; want %q", got, err, want)
	}

	delete(env, "LOCALAPPDATA")
	if got, err := HomeFrom(getenv, home); err != nil || got != filepath.Join(base, "user", brand.HiddenDir()) {
		t.Errorf("and with nothing else, the user's home: %q, %v", got, err)
	}
	if _, err := HomeFrom(getenv, func() (string, error) { return "", errors.New("no home") }); err == nil {
		t.Error("an unknown user home is an error, not a guess")
	}
}
