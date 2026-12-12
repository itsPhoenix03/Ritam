package sandbox

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"ritam/internal/brand"
)

// BuildEnv makes the complete environment for a sandboxed command from the
// parent's: only allowlisted names pass, secret-looking names never pass
// even when the human allowlisted them, and the private folders replace
// the parent's temp and home folders.
//
// This is the start of it: the names every program needs and the
// toolchains' own, the names that never pass, and the redirections every
// command gets. The per-tool redirections of caches and settings into the
// private home are not made yet, so a tool that writes to its cache in the
// real profile still tries to.
func BuildEnv(parent []string, p *Profile, passthrough []string, realHome bool) []string {
	set := map[string]string{
		"TEMP":                     p.TempDir,
		"TMP":                      p.TempDir,
		"TMPDIR":                   p.TempDir,
		"APPDATA":                  filepath.Join(p.HomeDir, "AppData", "Roaming"),
		"LOCALAPPDATA":             filepath.Join(p.HomeDir, "AppData", "Local"),
		brand.Title() + "_SANDBOX": "1",
	}
	if !realHome {
		set["HOME"], set["USERPROFILE"] = p.HomeDir, p.HomeDir
	}
	var out []string
	for _, kv := range parent {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		if _, redirected := set[envKey(name)]; redirected || neverPassed(name) {
			continue
		}
		if allowed(name) || listed(passthrough, name) || realHome && (envKey(name) == "HOME" || envKey(name) == "USERPROFILE") {
			out = append(out, kv)
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	return out
}

// envKey is a variable's name as the platform compares it: Windows ignores
// case (Path is PATH).
func envKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

// allowWindows and allowUnix are the names every command gets, beside the
// toolchains' (allowTools).
var (
	allowWindows = []string{"SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT", "PATH", "OS",
		"PROCESSOR_ARCHITECTURE", "PROCESSOR_IDENTIFIER", "PROCESSOR_LEVEL", "PROCESSOR_REVISION",
		"NUMBER_OF_PROCESSORS", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "CommonProgramFiles",
		"CommonProgramFiles(x86)", "CommonProgramW6432", "ProgramData", "ALLUSERSPROFILE", "PUBLIC", "USERNAME",
		"USERDOMAIN", "COMPUTERNAME", "LANG", "LC_ALL", "TERM", "TZ"}
	allowUnix  = []string{"PATH", "LANG", "TERM", "TZ", "USER", "LOGNAME", "SHELL"}
	allowTools = []string{"GOROOT", "GOPATH", "GOMODCACHE", "GOPROXY", "GONOSUMDB", "GOPRIVATE", "CARGO_HOME",
		"RUSTUP_HOME", "JAVA_HOME", "NUGET_PACKAGES", "VCPKG_ROOT", "VSINSTALLDIR", "VCToolsInstallDir", "INCLUDE",
		"LIB", "LIBPATH", "WindowsSdkDir", "CI", "NO_COLOR", "FORCE_COLOR"}
)

func allowed(name string) bool {
	if runtime.GOOS != "windows" && strings.HasPrefix(name, "LC_") {
		return true
	}
	list := allowUnix
	if runtime.GOOS == "windows" {
		list = allowWindows
	}
	return listed(list, name) || listed(allowTools, name)
}

// listed reports whether name is in list, as the platform compares names.
func listed(list []string, name string) bool {
	return slices.ContainsFunc(list, func(n string) bool { return envKey(n) == envKey(name) })
}

// The names that never reach a sandboxed command, whatever the settings
// say, compared without regard to case: what looks like a credential, a
// cloud or registry login, an agent's socket, or ritam's own variables,
// the hook's token among them.
var (
	secretWords = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "PRIVATE", "CREDENTIAL", "APIKEY",
		"API_KEY", "ACCESS_KEY", "SESSION", "COOKIE"}
	secretPrefixes = []string{"AWS_", "AZURE_", "ARM_", "GCP_", "GOOGLE_", "GH_", "GITHUB_", "GITLAB_", "NPM_",
		"NODE_AUTH", "ANTHROPIC_", "OPENAI_", "CLAUDE", "CODEX_", brand.Title() + "_", "DOCKER_", "VAULT_",
		"KUBE", "HF_", "HUGGING"}
	secretNames = []string{"SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_AGENT_INFO", "NETRC"}
)

func neverPassed(name string) bool {
	n := strings.ToUpper(name)
	for _, w := range secretWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	for _, p := range secretPrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return slices.Contains(secretNames, n)
}
