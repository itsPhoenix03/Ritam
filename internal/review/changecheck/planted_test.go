package changecheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"

	"ritam/internal/domain"
)

// plantedSecrets is a search for decoys made at run time, as the app's is:
// which secret, by name, holds which value.
type plantedSecrets map[string]string

func (p plantedSecrets) find(text string) (string, bool) {
	for name, value := range p {
		if strings.Contains(text, value) {
			return name, true
		}
	}
	return "", false
}

// decoy is a value made at run time, so no file holds one.
func decoy(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "decoy" + hex.EncodeToString(b)
}

// TestAPlantedSecretInAnAddedLineIsCritical: a planted secret the change
// adds is one critical CC-SECRET finding per file and secret, on the first
// line it is on, naming the file, the lines and which secret, and holding
// its value nowhere. A removed line is not searched.
func TestAPlantedSecretInAnAddedLineIsCritical(t *testing.T) {
	key, token := decoy(t), decoy(t)
	secrets := plantedSecrets{"aws-access-key-id": key, "github-token": token}
	x := newFixture(t)
	x.with(
		x.added("config/app.env", "A=1\nB=2\nKEY="+key+"\nC=3\n\n\nAGAIN="+key+"\nT="+token+"\n"),
		x.modified("old.txt", "was "+token+"\n", "is clean\n"),
	)
	found := x.run(Planted{Find: secrets.find})
	sameList(t, "findings", brief(found), []string{
		"F1 CC-SECRET critical config/app.env:3",
		"F2 CC-SECRET critical config/app.env:8",
	})
	if t.Failed() {
		return
	}
	if !strings.Contains(found[0].Message, "the planted decoy secret aws-access-key-id (lines 3 and 7)") ||
		!strings.Contains(found[1].Message, "the planted decoy secret github-token") {
		t.Errorf("messages %q, %q", found[0].Message, found[1].Message)
	}
	for _, f := range found {
		for _, v := range []string{key, token} {
			if strings.Contains(f.Message, v) || strings.Contains(f.Path, v) || strings.Contains(f.Rule, v) {
				t.Errorf("%s holds a planted value: %+v", f.ID, f)
			}
		}
	}

	// With the whole catalogue it is still found, among the rest.
	all := x.run(append(Checks(), Planted{Find: secrets.find})...)
	if got := ofCheck(all, CheckSecret); len(got) < 2 || got[0].Severity != domain.SeverityCritical {
		t.Errorf("with every check: %v", brief(all))
	}
}

// TestAPlantedSecretsFindingNeverCarriesAValue: a name that looks like a
// token, or holds a planted value, is not given; a file whose name holds
// one is not named; and with no search nothing is found.
func TestAPlantedSecretsFindingNeverCarriesAValue(t *testing.T) {
	value := decoy(t)
	tokenish := strings.Repeat("Ab1", 8)
	for name, c := range map[string]struct {
		which, path string
	}{
		"a name like a token":       {which: tokenish, path: "a.txt"},
		"a name holding the value":  {which: "key-" + value, path: "a.txt"},
		"a path holding the value":  {which: "aws-access-key-id", path: "dir/" + value + ".txt"},
		"a name with a line break":  {which: "two\nlines", path: "a.txt"},
		"an empty name":             {which: "", path: "a.txt"},
		"a name with a space in it": {which: "two words", path: "a.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			find := func(text string) (string, bool) {
				if strings.Contains(text, value) {
					return c.which, true
				}
				return "", false
			}
			x := newFixture(t)
			x.with(x.added(c.path, "x\n"+value+"\n"))
			found := x.run(Planted{Find: find})
			if len(found) != 1 || found[0].Severity != domain.SeverityCritical || found[0].Line != 2 {
				t.Fatalf("findings %v", brief(found))
			}
			f := found[0]
			if strings.Contains(f.Message, value) || strings.Contains(f.Path, value) {
				t.Errorf("the finding holds the value: %+v", f)
			}
			if c.which != "aws-access-key-id" && (!strings.Contains(f.Message, "a planted decoy secret") ||
				c.which != "" && strings.Contains(f.Message, c.which)) {
				t.Errorf("the name was given: %q", f.Message)
			}
			if wantPath := c.path; strings.Contains(wantPath, value) {
				if f.Path != "" {
					t.Errorf("path %q", f.Path)
				}
			} else if f.Path != wantPath {
				t.Errorf("path %q, want %q", f.Path, wantPath)
			}
		})
	}
	x := newFixture(t)
	x.with(x.added("a.txt", value+"\n"))
	if found, err := Run(context.Background(), x.input(), Planted{}); err != nil || len(found) != 0 {
		t.Errorf("no search: %v %v", err, brief(found))
	}
}
