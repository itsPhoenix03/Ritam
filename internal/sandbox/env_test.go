package sandbox

import (
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
		"My_Api_Key", "AWS_REGION", "aws_profile", "SSH_AUTH_SOCK", "CLAUDE_CODE_OAUTH",
		"DB_PASSWORD", "noequals", ""} {
		if _, ok := got[envKey(name)]; ok {
			t.Errorf("%s must not pass, even when listed", name)
		}
	}
	// npm's settings file is always the private home's, never the user's.
	if v := got[envKey("npm_config_userconfig")]; v != filepath.Join(p.HomeDir, ".npmrc") {
		t.Errorf("npm_config_userconfig=%q, want the private home's", v)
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

// TestBuildEnvAllowlist: every name on the platform's list and the
// toolchains', as the design lists them, passes with its value; a name
// nobody listed does not, and a name the human listed does.
func TestBuildEnvAllowlist(t *testing.T) {
	p := newPlace(t).profile()
	names := []string{"PATH", "LANG", "TERM", "TZ", "USER", "LOGNAME", "SHELL", "LC_CTYPE", "LC_ALL"}
	if runtime.GOOS == "windows" {
		names = []string{"SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT", "PATH", "OS",
			"PROCESSOR_ARCHITECTURE", "PROCESSOR_IDENTIFIER", "PROCESSOR_LEVEL", "PROCESSOR_REVISION",
			"NUMBER_OF_PROCESSORS", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "CommonProgramFiles",
			"CommonProgramFiles(x86)", "CommonProgramW6432", "ProgramData", "ALLUSERSPROFILE", "PUBLIC", "USERNAME",
			"USERDOMAIN", "COMPUTERNAME", "LANG", "LC_ALL", "TERM", "TZ"}
	}
	// GOPRIVATE is on the toolchains' list too, but it holds PRIVATE, and
	// the never-passed names win.
	names = append(names, "GOROOT", "GOPATH", "GOMODCACHE", "GOPROXY", "GONOSUMDB", "CARGO_HOME", "RUSTUP_HOME",
		"JAVA_HOME", "NUGET_PACKAGES", "VCPKG_ROOT", "VSINSTALLDIR", "VCToolsInstallDir", "INCLUDE", "LIB", "LIBPATH",
		"WindowsSdkDir", "CI", "NO_COLOR", "FORCE_COLOR")
	var parent []string
	want := map[string]string{}
	for i, name := range names {
		v := "value-" + strconv.Itoa(i)
		parent = append(parent, name+"="+v)
		want[envKey(name)] = v
	}
	parent = append(parent, "UNLISTED=x", "EDITOR=vi", "PYTHONPATH=/py", "MY_TOOL_DIR=/opt/tool", "GOFLAGS=-mod=mod",
		"GOPRIVATE=example.com")
	got := envMap(BuildEnv(parent, p, []string{"MY_TOOL_DIR"}, false))
	want["MY_TOOL_DIR"] = "/opt/tool"
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	for _, name := range []string{"UNLISTED", "EDITOR", "PYTHONPATH", "GOFLAGS", "GOPRIVATE"} {
		if _, ok := got[envKey(name)]; ok {
			t.Errorf("%s passed though nobody listed it", name)
		}
	}
}

// TestBuildEnvNeverPassesSecrets: a name that looks like a secret never
// passes, even when the human listed it, however it is written. Each name
// matches one rule only, so the table shows every word, prefix and exact
// name is checked.
func TestBuildEnvNeverPassesSecrets(t *testing.T) {
	p := newPlace(t).profile()
	names := []string{
		// a word anywhere in the name
		"MY_TOKEN", "app_secret", "Db_Password", "SMTP_PASSWD", "Signing_Private_Pem", "SERVICE_CREDENTIALS",
		"MapsApiKey", "stripe_api_key", "S3_ACCESS_KEY_ID", "Browser_Session", "JAR_COOKIE",
		// a prefix
		"AWS_REGION", "Azure_Tenant", "ARM_CLIENT_ID", "gcp_project", "GOOGLE_CLOUD_PROJECT", "GH_HOST",
		"github_actor", "GITLAB_HOST", "Npm_Config_Registry", "NODE_AUTH_USER", "ANTHROPIC_BASE_URL",
		"OPENAI_ORG", "ClaudeConfigDir", "CODEX_HOME", "ritam_hook_url", "RITAM_HOOK_TOKEN", "DOCKER_HOST",
		"VAULT_ADDR", "KUBECONFIG", "HF_HOME", "HuggingFace_Hub",
		// an exact name
		"SSH_AUTH_SOCK", "ssh_agent_pid", "GPG_AGENT_INFO", "Netrc",
	}
	var parent []string
	for i, name := range names {
		parent = append(parent, name+"=planted-"+strconv.Itoa(i))
	}
	env := BuildEnv(parent, p, names, true)
	got := envMap(env)
	for _, name := range names {
		if _, ok := got[envKey(name)]; ok {
			t.Errorf("%s passed though it looks like a secret", name)
		}
	}
	for _, kv := range env {
		if strings.Contains(kv, "planted-") {
			t.Errorf("a secret's value got through: %s", kv)
		}
	}
	for _, name := range []string{"SSH_AUTH_SOCKET", "MY_NETRC", "XSSH_AGENT_PID"} {
		if neverPassed(name) {
			t.Errorf("%s is only near an exact name and must not be taken for it", name)
		}
	}
}

// TestBuildEnvRedirectsTheToolsCachesAndSettings: every toolchain's cache
// and settings land in the private folders, whatever the parent had and
// however it wrote the name, and each variable is set once.
func TestBuildEnvRedirectsTheToolsCachesAndSettings(t *testing.T) {
	pl := newPlace(t)
	p := pl.profile()
	h, tmp := p.HomeDir, p.TempDir
	want := map[string]string{
		"GOCACHE": filepath.Join(h, "go-build"), "GOTMPDIR": tmp, "GOENV": filepath.Join(h, "go-env"),
		"npm_config_cache": filepath.Join(h, "npm-cache"), "npm_config_userconfig": filepath.Join(h, ".npmrc"),
		"YARN_CACHE_FOLDER": filepath.Join(h, "yarn-cache"), "PNPM_HOME": filepath.Join(h, "pnpm"),
		"PIP_CACHE_DIR": filepath.Join(h, "pip-cache"), "PYTHONPYCACHEPREFIX": filepath.Join(tmp, "pycache"),
		"PYTHONUSERBASE":   filepath.Join(h, "py"),
		"CARGO_TARGET_DIR": filepath.Join(pl.build, "target"),
		"DOTNET_CLI_HOME":  h, "MSBUILDDISABLENODEREUSE": "1", "DOTNET_CLI_TELEMETRY_OPTOUT": "1",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": filepath.Join(h, ".gitconfig"), "GIT_TERMINAL_PROMPT": "0",
	}
	parent := []string{"Temp=/real/tmp", "GOCACHE=/real/go-build", "gocache=/real/lower", "PIP_CACHE_DIR=/real/pip",
		"Git_Config_Global=/real/.gitconfig", "GIT_TERMINAL_PROMPT=1", "CARGO_TARGET_DIR=/real/target",
		"GOMODCACHE=/real/mod", "CARGO_HOME=/real/cargo", "NUGET_PACKAGES=/real/nuget", "GOPATH=/real/go"}
	passthrough := []string{"Temp", "GOCACHE", "PIP_CACHE_DIR", "Git_Config_Global", "GIT_TERMINAL_PROMPT",
		"CARGO_TARGET_DIR"}
	for _, realHome := range []bool{false, true} {
		env := BuildEnv(parent, p, passthrough, realHome)
		got := envMap(env)
		for k, v := range want {
			if got[envKey(k)] != v {
				t.Errorf("realHome=%v: %s=%q, want %q", realHome, k, got[envKey(k)], v)
			}
		}
		for k, v := range map[string]string{"GOMODCACHE": "/real/mod", "CARGO_HOME": "/real/cargo",
			"NUGET_PACKAGES": "/real/nuget", "GOPATH": "/real/go"} {
			if got[envKey(k)] != v {
				t.Errorf("%s is only read and stays the user's: got %q", k, got[envKey(k)])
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
	}

	p.WriteRoots = []string{pl.sbx}
	if v, ok := envMap(BuildEnv(nil, p, nil, false))["CARGO_TARGET_DIR"]; ok {
		t.Errorf("with only the private folders to write, cargo builds where it would, not in %q", v)
	}
	p.WriteRoots = []string{p.HomeDir, filepath.Join(p.TempDir, "x"), pl.build}
	if v := envMap(BuildEnv(nil, p, nil, false))["CARGO_TARGET_DIR"]; v != filepath.Join(pl.build, "target") {
		t.Errorf("cargo's output goes in the build folder, not the private ones: %q", v)
	}
}
