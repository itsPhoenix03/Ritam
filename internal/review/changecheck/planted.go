package changecheck

import (
	"context"
	"fmt"
	"slices"

	"ritam/internal/domain"
)

// Planted is the part of CC-SECRET that looks for the secrets ritam plants
// as decoys for the running tasks (honeytokens) in the lines a change adds.
// Their values are made when a task's run starts and only the app knows
// them, so the review's rules cannot match them; Find, the app's search
// for them, can. A planted secret written into the workspace means
// something read it where it was planted and passed it on, to every build,
// reviewer and commit that reads the file, so a hit is critical. The
// finding names the file, the lines and which secret, never its value.
//
// It is not in Checks: without the app's search it would find nothing,
// and a check that can find nothing must not look as if it ran.
type Planted struct {
	// Find reports whether a text holds a planted secret, and which one by
	// its name (ports.SecretScanner's Contains).
	Find func(text string) (which string, ok bool)
}

// ID is CheckSecret: a planted secret is a secret like any other to the
// human reading the findings.
func (Planted) ID() string { return CheckSecret }

// Run searches every added line, and gives one finding per file and secret,
// on the first line the secret is on.
func (p Planted) Run(ctx context.Context, _ Input, hunks []Hunk) []domain.ChangeFinding {
	if p.Find == nil {
		return nil
	}
	type key struct{ path, what string }
	lines := map[key][]int{}
	var order []key
	for _, h := range hunks {
		if ctx.Err() != nil {
			return nil
		}
		for i, l := range h.Added {
			which, ok := p.Find(l)
			if !ok {
				continue
			}
			k := key{p.path(h.Path), p.what(which)}
			if _, seen := lines[k]; !seen {
				order = append(order, k)
			}
			lines[k] = append(lines[k], h.NewLine+i)
		}
	}
	var out []domain.ChangeFinding
	for _, k := range order {
		ls := lines[k]
		out = append(out, domain.ChangeFinding{Severity: domain.SeverityCritical, Path: k.path, Line: slices.Min(ls),
			Message: fmt.Sprintf("Adds %s%s: something read it where ritam planted it and wrote it into the "+
				"workspace.", k.what, lineList(ls))})
	}
	return out
}

// what names the secret found as Find named it, when the name is plainly a
// name. A name that looks like a token, or holds a planted secret itself,
// is left out: the search is the app's, and a finding must never carry a
// value, whatever the search returns.
func (p Planted) what(which string) string {
	if plainName.MatchString(which) && !tokenRun.MatchString(which) {
		if _, holds := p.Find(which); !holds {
			return "the planted decoy secret " + which
		}
	}
	return "a planted decoy secret"
}

// path is the file a finding is placed on: none, for the change set as a
// whole, when its name holds a planted secret, which would otherwise be
// carried by the finding.
func (p Planted) path(rel string) string {
	if _, holds := p.Find(rel); holds {
		return ""
	}
	return rel
}
