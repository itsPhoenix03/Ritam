package sandbox

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// envMap reads an environment list, by the platform's names.
func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[envKey(k)] = v
	}
	return m
}

// TestBuildEnvPassesOnlyWhatIsAllowed: the names every program needs pass;
// anything else only when the human listed it, and never one that looks
// like a secret or is ritam's own, however it is written.
func TestBuildEnvPassesOnlyWhatIsAllowed(t *testing.T) {
	pl := newPlace(t)
	p := pl.profile()
	path := "PATH"
	if runtime.GOOS == "windows" {
		path = "Path"
	}
	parent := []string{
		path + "=/bin", "LANG=C", "GOPATH=/go", "MY_TOOL_DIR=/opt/tool", "UNLISTED=x",
		"RITAM_HOOK_TOKEN=t0k3n", "ritam_hook_url=http://127.0.0.1:1", "GITHUB_TOKEN=gh", "My_Api_Key=k",
		"AWS_REGION=eu", "aws_profile=p", "SSH_AUTH_SOCK=/tmp/agent", "npm_config_userconfig=/home/me/.npmrc",
		"CLAUDE_CODE_OAUTH=o", "DB_PASSWORD=pw", "noequals", "=C:=C:\\",
	}
	passthrough := []string{"MY_TOOL_DIR", "GITHUB_TOKEN", "db_password", "SSH_AUTH_SOCK"}
	got := envMap(BuildEnv(parent, p, passthrough, false))

	for _, name := range []string{"PATH", "LANG", "GOPATH", "MY_TOOL_DIR"} {
		if _, ok := got[envKey(name)]; !ok {
			t.Errorf("%s must pass: %v", name, got)
		}
	}
	for _, name := range []string{"UNLISTED", "RITAM_HOOK_TOKEN", "RITAM_HOOK_URL", "ritam_hook_url", "GITHUB_TOKEN",
		"My_Api_Key", "AWS_REGION", "aws_profile", "SSH_AUTH_SOCK", "npm_config_userconfig", "CLAUDE_CODE_OAUTH",
		"DB_PASSWORD", "noequals", ""} {
		if _, ok := got[envKey(name)]; ok {
			t.Errorf("%s must not pass, even when listed", name)
		}
	}
	for _, v := range got {
		if v == "t0k3n" || v == "gh" || v == "pw" {
			t.Errorf("a secret's value got through: %v", got)
		}
	}
}

// TestBuildEnvRedirectsTheTempAndHomeFolders: every command gets its own
// temp and home folders, not the user's, and is told it is sandboxed.
func TestBuildEnvRedirectsTheTempAndHomeFolders(t *testing.T) {
	pl := newPlace(t)
	p := pl.profile()
	parent := []string{"TEMP=/real/tmp", "TMP=/real/tmp", "HOME=/real/home", "USERPROFILE=C:\\Users\\me",
		"APPDATA=C:\\Users\\me\\AppData\\Roaming", "LOCALAPPDATA=C:\\Users\\me\\AppData\\Local"}
	env := BuildEnv(parent, p, []string{"TEMP", "HOME"}, false)
	got := envMap(env)
	want := map[string]string{
		"TEMP": p.TempDir, "TMP": p.TempDir, "TMPDIR": p.TempDir, "HOME": p.HomeDir, "USERPROFILE": p.HomeDir,
		"APPDATA":       filepath.Join(p.HomeDir, "AppData", "Roaming"),
		"LOCALAPPDATA":  filepath.Join(p.HomeDir, "AppData", "Local"),
		"RITAM_SANDBOX": "1",
	}
	for k, v := range want {
		if got[envKey(k)] != v {
			t.Errorf("%s=%q, want %q", k, got[envKey(k)], v)
		}
	}
	seen := map[string]int{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		seen[envKey(k)]++
	}
	for k, n := range seen {
		if n > 1 {
			t.Errorf("%s is set %d times: %v", k, n, env)
		}
	}

	real := envMap(BuildEnv(parent, p, nil, true))
	if real["HOME"] != "/real/home" || real[envKey("USERPROFILE")] != `C:\Users\me` {
		t.Errorf("with realHome the home is the user's own: %v", real)
	}
	if real["TEMP"] != p.TempDir || real[envKey("LOCALAPPDATA")] != filepath.Join(p.HomeDir, "AppData", "Local") {
		t.Errorf("realHome keeps only the home: %v", real)
	}
	if slices.ContainsFunc(BuildEnv(nil, p, nil, true), func(kv string) bool { return strings.HasPrefix(kv, "HOME=") }) {
		t.Error("with realHome and no home in the parent, none is made up")
	}
}
