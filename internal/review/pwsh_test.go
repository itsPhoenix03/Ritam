package review

import (
	"slices"
	"strings"
	"testing"
	"time"

	"ritam/internal/domain"
	"ritam/internal/ports"
	"ritam/internal/review/facts"
)

// psAnswer is a PowerShell parser answering every text with r.
type psAnswer struct{ r *facts.PSReading }

func (a psAnswer) ParsePowerShell(string, time.Time) (*facts.PSReading, error) { return a.r, nil }

// psRemoveHome is a reading holding Remove-Item -Recurse -Force ~, which
// none of the texts sent here holds.
func psRemoveHome() *facts.PSReading {
	head := facts.PSElement{Kind: "string", Text: "Remove-Item", Value: "Remove-Item", Quote: "BareWord"}
	return &facts.PSReading{Errors: []string{}, Commands: []facts.PSCommand{{
		Text: "Remove-Item -Recurse -Force ~", Name: "Remove-Item", Head: &head, Args: []facts.PSElement{
			{Kind: "param", Text: "-Recurse", Param: "Recurse"}, {Kind: "param", Text: "-Force", Param: "Force"},
			{Kind: "string", Text: "~", Value: "~", Quote: "BareWord"}}}}}
}

func powershell(cmd string) map[string]string { return map[string]string{"command": cmd} }

// TestPowerShellsReadingOnlyMakesTheReviewStricter: a command only
// PowerShell's own parser finds is refused as any other would be, and a
// parse error only it reports is asked about; a call ritam's parser has
// refused stays refused whatever PowerShell's reading holds.
func TestPowerShellsReadingOnlyMakesTheReviewStricter(t *testing.T) {
	plain := testEnv(ports.TurnScope{})
	added := plain
	added.PowerShell = psAnswer{psRemoveHome()}
	r := newScriptRig(t, Settings{}, &fakeAsker{}, plain)
	if code, msg := r.run(t, "PowerShell", powershell("Get-ChildItem src")); code != 0 {
		t.Fatalf("ritam's parser alone: exit %d: %s", code, msg)
	}
	r = newScriptRig(t, Settings{}, &fakeAsker{}, added)
	code, msg := r.run(t, "PowerShell", powershell("Get-ChildItem src"))
	if code != blockExit || r.last().Decision != Deny || !strings.Contains(msg, "destroy.recursive-delete.outside: Remove-Item -Recurse -Force ~") {
		t.Errorf("a command only PowerShell's reading has: exit %d: %s %+v", code, msg, r.last())
	}

	errs := plain
	errs.PowerShell = psAnswer{&facts.PSReading{Commands: []facts.PSCommand{},
		Errors: []string{"EmptyPipeElement: An empty pipe element is not allowed."}}}
	asker := &fakeAsker{answer: Answer{Allow: false, Note: "no"}}
	r = newScriptRig(t, Settings{Level: domain.AccessBuildAndTest}, asker, errs)
	if code, msg := r.run(t, "PowerShell", powershell("Get-ChildItem src")); code != blockExit || !r.last().Asked {
		t.Errorf("a parse error only PowerShell reports: exit %d: %s %+v", code, msg, r.last())
	}

	empty := plain
	empty.PowerShell = psAnswer{&facts.PSReading{Commands: []facts.PSCommand{}, Errors: []string{}}}
	r = newScriptRig(t, Settings{}, &fakeAsker{}, empty)
	if code, msg := r.run(t, "PowerShell", powershell("git push --force origin main")); code != blockExit ||
		!strings.Contains(msg, "git.push-force") {
		t.Errorf("ritam's refusal stands: exit %d: %s", code, msg)
	}
}

// TestPowerShellsOwnParserFindsAFunctionsBody: with the real PowerShell, a
// function defined and never called is read, and its deletion of the home
// folder refused; ritam's parser alone reads the body only where it is
// called.
func TestPowerShellsOwnParserFindsAFunctionsBody(t *testing.T) {
	exe := facts.FindPowerShell()
	if exe == "" {
		t.Skip("no PowerShell on this machine")
	}
	h := facts.NewPowerShellHelper(exe)
	t.Cleanup(h.Close)
	if _, err := h.Ready(time.Now().Add(60 * time.Second)); err != nil {
		t.Fatal(err)
	}
	cmd := "function Reset-Home { Remove-Item -Recurse -Force ~ }"
	plain := testEnv(ports.TurnScope{})
	r := newScriptRig(t, Settings{}, &fakeAsker{}, plain)
	if code, msg := r.run(t, "PowerShell", powershell(cmd)); code != 0 {
		t.Fatalf("ritam's parser alone: exit %d: %s", code, msg)
	}
	env := plain
	env.PowerShell = h
	r = newScriptRig(t, Settings{}, &fakeAsker{}, env)
	code, msg := r.run(t, "PowerShell", powershell(cmd))
	if code != blockExit || r.last().Decision != Deny || !slices.ContainsFunc(r.last().Findings, func(f Finding) bool {
		return strings.Contains(f.Evidence, "~") || strings.Contains(f.Evidence, "/home/me")
	}) {
		t.Errorf("exit %d: %s %+v", code, msg, r.last())
	}
}
