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
// the parent's temp and home folders and the tools' caches and settings.
//
// A redirected name always gets ritam's value, whatever the parent or the
// human's list says, so a command can neither write a cache into the real
// profile nor read the user's tokens from a tool's own settings file. With
// realHome only HOME and USERPROFILE stay the user's: the caches and the
// tools' settings are redirected all the same.
func BuildEnv(parent []string, p *Profile, passthrough []string, realHome bool) []string {
	set := redirections(p)
	if !realHome {
		set["HOME"], set["USERPROFILE"] = p.HomeDir, p.HomeDir
	}
	// The parent's names are compared as the platform compares them, so
	// Windows' Temp or NPM_CONFIG_CACHE cannot slip past a redirection
	// written in another case.
	redirected := make(map[string]bool, len(set))
	for k := range set {
		redirected[envKey(k)] = true
	}
	var out []string
	for _, kv := range parent {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		if redirected[envKey(name)] || neverPassed(name) {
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

// redirections are the variables every sandboxed command gets whatever
// its parent had: its own temp and application-data folders, and the
// caches and settings of the common toolchains moved into its private
// home or temp folder. A low-integrity process cannot write the user's
// profile, so a cache left there fails the build; a settings file left
// there may hold the user's registry or git credentials. GOMODCACHE,
// GOPATH, CARGO_HOME and NUGET_PACKAGES stay the user's: they are only
// read, and with the network off nothing could be downloaded into them.
func redirections(p *Profile) map[string]string {
	home := p.HomeDir
	set := map[string]string{
		"TEMP":         p.TempDir,
		"TMP":          p.TempDir,
		"TMPDIR":       p.TempDir,
		"APPDATA":      filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA": filepath.Join(home, "AppData", "Local"),

		"GOCACHE":  filepath.Join(home, "go-build"),
		"GOTMPDIR": p.TempDir,
		"GOENV":    filepath.Join(home, "go-env"),

		// The npm settings file is the private home's, which holds no
		// real token: the user's own .npmrc may hold one.
		"npm_config_cache":      filepath.Join(home, "npm-cache"),
		"npm_config_userconfig": filepath.Join(home, ".npmrc"),
		"YARN_CACHE_FOLDER":     filepath.Join(home, "yarn-cache"),
		"PNPM_HOME":             filepath.Join(home, "pnpm"),

		"PIP_CACHE_DIR":       filepath.Join(home, "pip-cache"),
		"PYTHONPYCACHEPREFIX": filepath.Join(p.TempDir, "pycache"),
		"PYTHONUSERBASE":      filepath.Join(home, "py"),

		"DOTNET_CLI_HOME":             home,
		"MSBUILDDISABLENODEREUSE":     "1",
		"DOTNET_CLI_TELEMETRY_OPTOUT": "1",

		// git reads no system settings and the private home's global
		// ones, which name no credential helper, and never asks for a
		// password on a terminal nobody watches.
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   filepath.Join(home, ".gitconfig"),
		"GIT_TERMINAL_PROMPT": "0",

		brand.Title() + "_SANDBOX": "1",
	}
	if build := buildDir(p); build != "" {
		set["CARGO_TARGET_DIR"] = filepath.Join(build, "target")
	}
	return set
}

// buildDir is the write root a build's output belongs in: the first one
// that is not the command's private folders, nor holds or lies in them.
// It is "" when there is none, and cargo then builds where it would.
func buildDir(p *Profile) string {
	for _, root := range p.WriteRoots {
		private := false
		for _, dir := range []string{p.TempDir, p.HomeDir} {
			if dir != "" && (within(root, dir) || within(dir, root)) {
				private = true
			}
		}
		if !private {
			return root
		}
	}
	return ""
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
// toolchains' (allowTools). A name on these lists that also looks like a
// secret still never passes: GOPRIVATE holds PRIVATE, so a command never
// gets it, and Go then treats every module as public, which with the
// network off changes nothing.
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
