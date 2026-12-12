package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"ritam/internal/app"
	"ritam/internal/sandbox"
)

// cmdSandbox runs `ritam sandbox status`.
func cmdSandbox(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "status" {
		what := ""
		if len(args) > 0 {
			what = args[0]
		}
		return fmt.Errorf("unknown sandbox command %q%s", what, commandUsage())
	}
	fs, cfgPath, err := commandFlags("sandbox status", args[1:], nil)
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("sandbox status takes no arguments, got %q", fs.Arg(0))
	}
	cfg, _, err := prepare(cfgPath)
	if err != nil {
		return err
	}
	m, err := app.NewSandboxManager(cfg, os.Getenv, nil)
	if err != nil {
		return err
	}
	s := cfg.Sandbox
	fmt.Fprintf(out, "settings: backend %s, requireVerified %t, network %s\n\n", s.Backend, s.RequireVerified, s.Network.Mode)
	fmt.Fprintln(out, "backends, strongest first:")
	for _, b := range m.Status(context.Background()) {
		if !b.Available {
			fmt.Fprintf(out, "  %-22s not available: %s\n", b.Name, b.Why)
			continue
		}
		fmt.Fprintf(out, "  %-22s available\n", b.Name)
		fmt.Fprintf(out, "  %-22s claims:   %s\n", "", capList(b.Claims))
		verified := "nothing yet"
		if len(b.Verified) > 0 {
			verified = capList(b.Verified) + " (" + b.VerifiedAt.Format("2006-01-02 15:04") + ")"
		}
		fmt.Fprintf(out, "  %-22s verified: %s\n", "", verified)
	}
	need := m.BuilderNeeds()
	fmt.Fprintf(out, "\na builder's commands need: %s\n", capList(need))
	if b, err := m.Choose(sandbox.PurposeAgentCommand, need); err == nil {
		fmt.Fprintf(out, "they would run in: %s\n", b.Name())
	} else {
		fmt.Fprintf(out, "no backend serves them: %v\n", err)
	}
	return nil
}

func capList(caps []sandbox.Capability) string {
	if len(caps) == 0 {
		return "none"
	}
	s := make([]string, len(caps))
	for i, c := range caps {
		s[i] = string(c)
	}
	return strings.Join(s, ", ")
}
