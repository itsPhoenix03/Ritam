package domain

import (
	"strings"
	"testing"
)

// TestModelNamesThatCLIsUseAreAccepted: the forms the providers document,
// Bedrock and local models among them, and "" for the CLI's own default.
func TestModelNamesThatCLIsUseAreAccepted(t *testing.T) {
	for _, m := range []string{
		"",
		"sonnet",
		"opus",
		"o3",
		"gpt-5.1-codex",
		"sonnet[1m]",
		"claude-opus-4-1@20250805",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0",
		"gpt-oss:20b",
		"openai/gpt-oss-120b",
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-5-20250929-v1:0",
		strings.Repeat("a", 200),
	} {
		if err := CheckModelName(m); err != nil {
			t.Errorf("CheckModelName(%q) = %v, want nil", m, err)
		}
	}
}

// TestModelNamesThatCouldBeReadAsSyntaxAreRefused: a model name reaches the
// CLI's command line, which cmd.exe re-reads for an npm shim, quotes and &
// included, and an option parser reads a leading '-' as an option.
func TestModelNamesThatCouldBeReadAsSyntaxAreRefused(t *testing.T) {
	for _, m := range []string{
		`gpt" & echo pwned & rem "`,
		"gpt&calc",
		"gpt%PATH%",
		"gpt^x",
		"gpt|x",
		"gpt<x",
		"gpt>x",
		"gpt 6",
		"gpt\n6",
		"gpt\t6",
		"gpt\x006",
		"gpt'6",
		"gpt`6",
		"gpt$(x)",
		"gpt;x",
		"gpt!x",
		"gpt(x)",
		"gpt\\x",
		"--dangerously-bypass-approvals-and-sandbox",
		"-m",
		".hidden",
		"modèle",
		strings.Repeat("a", 201),
	} {
		if err := CheckModelName(m); err == nil {
			t.Errorf("CheckModelName(%q) = nil, want an error", m)
		}
	}
}

// TestAgentNames: an agent's name reaches file paths (its settings file, its
// build folder), so it must be one file name, and the system's own senders
// are not agents.
func TestAgentNames(t *testing.T) {
	for _, name := range []string{"lead", "opus-2", "codex_1", "Reviewer.A", "a", strings.Repeat("a", 64)} {
		if err := CheckAgentName(name); err != nil {
			t.Errorf("CheckAgentName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{
		"", "../x", "..", ".", "a b", "a/b", `a\b`, "x:y", "-x", ".x", "_x", "é",
		"human", "Human", "orchestrator", "ORCHESTRATOR", "*",
		strings.Repeat("a", 65),
	} {
		if err := CheckAgentName(name); err == nil {
			t.Errorf("CheckAgentName(%q) = nil, want an error", name)
		}
	}
}

// TestSessionIDs: a resumed session's id is on the CLI's command line, so
// the ids both CLIs use pass, and one an option parser or a shell could
// read as anything but an id does not.
func TestSessionIDs(t *testing.T) {
	for _, id := range []string{
		"3f2c7b9e-1d4a-4c1e-9b2a-0f6d5e4c3b2a", // a Claude session UUID
		"0199a213-81c0-7800-8aa1-bbab2a035a53", // a Codex thread id
		"thread-1", "a", "x.y:z_1", strings.Repeat("a", 128),
	} {
		if err := CheckSessionID(id); err != nil {
			t.Errorf("CheckSessionID(%q) = %v, want nil", id, err)
		}
	}
	for _, id := range []string{
		"", "-", "--dangerously-bypass-approvals-and-sandbox", `x" & calc & rem "`,
		"a b", "a\nb", "a/b", `a\b`, "a&b", "a%b", "a^b", "a|b", "a<b", "a>b", `a"b`, "a'b",
		".x", "_x", ":x", "é", strings.Repeat("a", 129),
	} {
		if err := CheckSessionID(id); err == nil {
			t.Errorf("CheckSessionID(%q) = nil, want an error", id)
		}
	}
}
