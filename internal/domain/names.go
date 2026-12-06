package domain

import (
	"fmt"
	"regexp"
	"strings"
)

// Names read from a project folder reach CLI command lines and file paths,
// and the folder travels with clones, so each is checked before use. On
// Windows, cmd.exe once re-read the arguments to an npm-installed CLI, quotes
// and & included, and a model name like `gpt" & <command> & rem "` ran the
// command. proc now keeps arguments from cmd.exe; these checks stop such a
// name before it gets that far. These are the identifier rules; check a name
// here rather than with a pattern of your own.
var (
	// modelName allows what the providers' model ids use: Bedrock ids and
	// ARNs (. : /), dated versions (@), context sizes ([1m]) and local tags
	// (gpt-oss:20b). It starts with a letter or digit, so an option parser
	// cannot read it as an option.
	modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]{0,199}$`)
	// agentName is one file name on every system: an agent's name becomes
	// its settings file (claude-<name>.settings.json) and its build folder.
	agentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// sessionID is what the CLIs resume by: Claude's session UUIDs and
	// Codex's thread ids both fit. It starts with a letter or digit, so an
	// option parser cannot read it as an option.
	sessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// CheckSessionID refuses a session id a shell or an option parser could
// read as anything but an id: the sessions file travels with the project,
// and a resumed session's id is on the CLI's command line.
func CheckSessionID(s string) error {
	if sessionID.MatchString(s) {
		return nil
	}
	return fmt.Errorf("session id %q: use up to 128 letters, digits and . _ - :, starting with a letter or digit", s)
}

// CheckModelName refuses a model name a shell or an option parser could
// read as anything but a name. "" (the CLI's own default) is allowed.
func CheckModelName(s string) error {
	if s == "" || modelName.MatchString(s) {
		return nil
	}
	return fmt.Errorf("model %q: use up to 200 letters, digits and . _ - : / @ [ ], starting with a letter or digit", s)
}

// CheckAgentName refuses an agent name that is not one plain file name, or
// that the system uses for itself: an agent called human or orchestrator
// could not be told apart from them. The reserved names are refused in any
// case, as a display name shows them in capitals anyway.
func CheckAgentName(s string) error {
	if IsReservedAgentID(AgentID(strings.ToLower(s))) {
		return fmt.Errorf("agent name %q is reserved; choose another", s)
	}
	if !agentName.MatchString(s) {
		return fmt.Errorf("agent name %q: use up to 64 letters, digits and . _ -, starting with a letter or digit", s)
	}
	return nil
}
