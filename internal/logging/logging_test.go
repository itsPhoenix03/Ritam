package logging

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRedactRemovesCredentialShapedText guards a hard requirement: API keys,
// tokens, cookies and secrets must never reach the log, including when they
// arrive inside untrusted agent output.
func TestRedactRemovesCredentialShapedText(t *testing.T) {
	cases := []string{
		"sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789",
		"Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
		"api_key=super-secret-value",
		"password: hunter2hunter2",
		"Set-Cookie: session=abc123def456; Path=/",
	}
	for _, in := range cases {
		got := Redact(in)
		if !strings.Contains(got, "[REDACTED]") {
			t.Errorf("Redact(%q) = %q, expected redaction", in, got)
		}
	}
}

func TestRedactKeepsOrdinaryText(t *testing.T) {
	in := "The cookie is created with Path=/ but logout clears it using Path=/api."
	if got := Redact(in); got != in {
		t.Errorf("Redact rewrote ordinary text: %q", got)
	}
}

// TestFileLoggerRedactsAttributes checks the slog handler, not just the helper:
// a secret passed as a structured attribute must not land on disk either.
func TestFileLoggerRedactsAttributes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.log")
	log, err := New(Options{Level: "debug", Format: "text", File: path})
	if err != nil {
		t.Fatal(err)
	}
	log.Info("agent output", "api_key", "sk-live-should-not-appear", "taskId", "TASK-001")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	if strings.Contains(body, "sk-live-should-not-appear") {
		t.Fatal("a secret reached the log file")
	}
	if !strings.Contains(body, "TASK-001") {
		t.Error("correlation fields must survive redaction")
	}
}

// TestCorrelationLoggers checks that the tracing fields are attached.
func TestCorrelationLoggers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ritam.log")
	log, err := New(Options{Level: "debug", Format: "json", File: path})
	if err != nil {
		t.Fatal(err)
	}
	log.ForTask("TASK-007").ForAgent("opus").Info("working")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(path)
	body := string(data)
	for _, want := range []string{"TASK-007", "opus", "taskId", "agentId"} {
		if !strings.Contains(body, want) {
			t.Errorf("log line %q missing %q", body, want)
		}
	}
}

func TestDiscardLoggerIsSafe(t *testing.T) {
	l := NewDiscard()
	l.Info("no output expected")
	if err := l.Close(); err != nil {
		t.Errorf("Close on a discard logger: %v", err)
	}
}

// TestErrorsAndListsAreRedactedToo: only string attributes were redacted,
// so a credential inside an error or a list reached the log file.
func TestErrorsAndListsAreRedactedToo(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		path := filepath.Join(t.TempDir(), "ritam.log")
		log, err := New(Options{Level: "debug", Format: format, File: path})
		if err != nil {
			t.Fatal(err)
		}
		log.Warn("call failed", "error", errors.New("claude: exit 1: api_key=sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAA"))
		log.Warn("wrapped", "error", fmt.Errorf("run: %w", errors.New("Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9")))
		log.Warn("args", "args", []string{"--api-key", "sk-ant-api03-BBBBBBBBBBBBBBBBBBBBBBBB"})
		log.With("cmd", []string{"curl", "-H", "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ8"}).Info("later")
		log.Info("grouped", slog.Group("req", slog.Any("headers", map[string]string{"x": "sk-ant-api03-CCCCCCCCCCCCCCCCCCCCCCCC"})))
		_ = log.Close()
		data, _ := os.ReadFile(path)
		for _, secret := range []string{"sk-ant-api03-A", "sk-ant-api03-B", "sk-ant-api03-C",
			"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9", "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ8"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s: %s reached the log:\n%s", format, secret, data)
			}
		}
	}
}

// logLines logs through a file logger in format and gives what reached the
// file.
func logLines(t *testing.T, format string, write func(*Logger)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ritam.log")
	log, err := New(Options{Level: "debug", Format: format, File: path})
	if err != nil {
		t.Fatal(err)
	}
	write(log)
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestAttributesWithoutSecretsKeepTheirKind: a value is rendered as text
// only to be checked; one with no secret in it is logged as it was.
func TestAttributesWithoutSecretsKeepTheirKind(t *testing.T) {
	data := logLines(t, "json", func(log *Logger) {
		log.Info("plain", "list", []string{"a", "b"}, "n", 42)
	})
	var rec struct {
		List []string `json:"list"`
		N    int      `json:"n"`
	}
	if err := json.Unmarshal([]byte(data), &rec); err != nil || len(rec.List) != 2 || rec.List[1] != "b" || rec.N != 42 {
		t.Errorf("a list stays a list and a number a number (%v): %s", err, data)
	}
}

// panicky is an error whose Error method panics on a nil pointer.
type panicky struct{ msg string }

func (e *panicky) Error() string { return e.msg }

// TestANilErrorPointerIsLogged: rendering a value to check it must not
// panic on a nil pointer whose Error method would.
func TestANilErrorPointerIsLogged(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		var e *panicky
		data := logLines(t, format, func(log *Logger) { log.Warn("nil error", "error", e) })
		if !strings.Contains(data, "nil error") {
			t.Errorf("%s: the line is logged: %q", format, data)
		}
	}
}

// awsKeyID has the shape of an AWS access key id. It is written in two
// parts so that a secret scanner reading the source, such as a code host's
// push protection, does not take it for a leaked key.
const awsKeyID = "AKIA" + "ABCDEFGHIJKLMNOP"

// TestRedactRemovesTokensWithoutAKey: tokens recognizable by their shape
// alone, and a private key with its body.
func TestRedactRemovesTokensWithoutAKey(t *testing.T) {
	for _, secret := range []string{
		"ghp_" + strings.Repeat("a1", 18), "gho_" + strings.Repeat("B2", 18), "ghs_" + strings.Repeat("c3", 18),
		"github_pat_" + strings.Repeat("D4_", 8), awsKeyID,
	} {
		if got := Redact("before " + secret + " after"); got != "before [REDACTED] after" {
			t.Errorf("Redact(%q) = %q", secret, got)
		}
	}
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU=\n-----END OPENSSH PRIVATE KEY-----"
	if got := Redact("before " + key + " after"); got != "before [REDACTED] after" {
		t.Errorf("a private key goes with its body: %q", got)
	}
	cut := "before -----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun"
	if got := Redact(cut); got != "before [REDACTED]" {
		t.Errorf("a key cut short goes to the end of the text: %q", got)
	}
	if got := Redact("ghp_short AKIA1234 -----BEGIN PUBLIC KEY-----"); strings.Contains(got, "[REDACTED]") {
		t.Errorf("what only looks like a token is kept: %q", got)
	}
}

// TestEveryKindOfValueIsChecked: a token in a list, a byte slice (which the
// text handler writes as text) and a struct field named for a secret.
func TestEveryKindOfValueIsChecked(t *testing.T) {
	type creds struct{ User, Token string }
	gh := "ghp_" + strings.Repeat("Z9", 18)
	for _, format := range []string{"text", "json"} {
		data := logLines(t, format, func(log *Logger) {
			log.Info("args", "args", []string{"--token-file", gh})
			log.Info("output", "stdout", []byte("export AWS_KEY="+awsKeyID))
			log.Info("config", "creds", creds{User: "me", Token: "hunter2hunter2"})
		})
		for _, secret := range []string{gh, awsKeyID, "hunter2hunter2"} {
			if strings.Contains(data, secret) {
				t.Errorf("%s: %s reached the log:\n%s", format, secret, data)
			}
		}
	}
}

// TestRedactExactRemovesPlantedValues: a value ritam knows exactly is
// removed from the log file, in the message and in every attribute,
// whatever its shape, while it is held, and only then.
func TestRedactExactRemovesPlantedValues(t *testing.T) {
	// The value is written in two parts for the reason given at awsKeyID.
	const value = "q7Wz0pLm3nB8vX2cT5yR" + "9uK1aD4fG6hJ0sE3iO8w"
	const short = "q7Wz0pLm3nB8"
	if got := Redact("export SECRET_THING " + value); got != "export SECRET_THING "+value {
		t.Fatalf("no pattern catches the test's value, so the test shows RedactExact does: %q", got)
	}
	stop := RedactExact(value, "")
	stopShort := RedactExact(short)
	again := RedactExact(value)

	path := filepath.Join(t.TempDir(), "ritam.log")
	log, err := New(Options{Level: "debug", Format: "json", File: path})
	if err != nil {
		t.Fatal(err)
	}
	log.Info("agent said "+value, "reply", "the key is "+value, "err", errors.New("sent "+value),
		"list", []string{value})
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), value) || strings.Contains(string(data), short) {
		t.Fatalf("a held value reached the log file:\n%s", data)
	}
	if got := Redact(value); got != "[REDACTED]" {
		t.Errorf("the longer value goes whole, not around the shorter: %q", got)
	}

	stopShort()
	stop()
	stop()
	if got := Redact(value); got != "[REDACTED]" {
		t.Errorf("a value held twice stays held until both let go: %q", got)
	}
	again()
	if got := Redact(value + " " + short); got != value+" "+short {
		t.Errorf("a value let go is logged as it is: %q", got)
	}
}
