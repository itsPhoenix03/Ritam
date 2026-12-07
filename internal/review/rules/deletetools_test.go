package rules

import (
	"slices"
	"testing"

	"ritam/internal/review/facts"
)

// TestDeleteToolRulesFollowTheirModels: the rules for rimraf and del-cli,
// and the rsync and robocopy rules for targets outside the workspace,
// copy the rules they extend, so a target one of them refuses the other
// refuses too.
func TestDeleteToolRulesFollowTheirModels(t *testing.T) {
	s, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	get := func(id string) *Rule {
		r := s.Rule(id)
		if r == nil || r.match == nil {
			t.Fatalf("no rule %s", id)
		}
		return r
	}
	same := func(a, b []string) bool {
		a, b = slices.Clone(a), slices.Clone(b)
		slices.Sort(a)
		slices.Sort(b)
		return slices.Equal(a, b)
	}
	tools := []string{"rimraf", "del-cli"}
	for _, level := range []string{"outside", "unknown-target", "workspace"} {
		tool, model := get("destroy.recursive-delete-tool."+level), get("destroy.recursive-delete."+level)
		if tool.Severity != model.Severity {
			t.Errorf("%s: severity %s, want %s", tool.ID, tool.Severity, model.Severity)
		}
		if !same(tool.match.program, tools) {
			t.Errorf("%s: programs %v, want %v", tool.ID, tool.match.program, tools)
		}
		if !same(tool.match.path.access, model.match.path.access) || !same(tool.match.path.zone, model.match.path.zone) {
			t.Errorf("%s: path %v %v, want %v %v", tool.ID, tool.match.path.access, tool.match.path.zone,
				model.match.path.access, model.match.path.zone)
		}
	}
	outside := get("destroy.recursive-delete.outside").match.path.zone
	for _, id := range []string{"destroy.rsync-delete", "destroy.robocopy-mirror"} {
		out, model := get(id+".outside"), get(id)
		if !same(out.match.program, model.match.program) || !same(out.match.flagsAny, model.match.flagsAny) ||
			!same(out.OS, model.OS) {
			t.Errorf("%s: programs %v, flags %v, os %v; want those of %s", out.ID, out.match.program,
				out.match.flagsAny, out.OS, id)
		}
		if !same(out.match.path.access, []string{"write", "delete"}) || !same(out.match.path.zone, outside) {
			t.Errorf("%s: path %v %v, want write and delete in %v", out.ID, out.match.path.access,
				out.match.path.zone, outside)
		}
	}
	// The rules for deletes of what a listing finds name the tools too.
	for _, id := range []string{"destroy.bulk-delete", "destroy.piped-delete.outside"} {
		for _, p := range tools {
			if !slices.Contains(get(id).match.program, p) {
				t.Errorf("%s does not name %s", id, p)
			}
		}
	}
}

// TestDestructiveCodeOutside: content.destructive-code-outside fires on a
// delete call whose first argument is the root, a user's folder or the
// home folder, written out or computed, and not on a deeper path, which
// is usually the workspace, or on a call that only ends in rm.
func TestDestructiveCodeOutside(t *testing.T) {
	s, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	r := s.Rule("content.destructive-code-outside")
	if r == nil {
		t.Fatal("no rule content.destructive-code-outside")
	}
	env := exampleEnv("linux")
	for _, tc := range []struct {
		code string
		want bool
	}{
		{`import shutil; shutil.rmtree('/home/me')`, true},
		{`require('fs').rmSync(require('os').homedir(), {recursive: true})`, true},
		{`fs.rmSync(require("node:os").homedir(), {recursive: true})`, true},
		{`import os, shutil; shutil.rmtree(os.path.expanduser('~'))`, true},
		{`from pathlib import Path; import shutil; shutil.rmtree(Path.home())`, true},
		{`os.RemoveAll(os.Getenv("HOME"))`, true},
		{`os.RemoveAll(os.Getenv("USERPROFILE"))`, true},
		{`shutil.rmtree(os.environ['HOME'])`, true},
		{`fs.rmSync(os.homedir(), {recursive: true})`, true},
		{`shutil.rmtree(r'C:\Users\me')`, true},
		{`fs.rmSync('C:\\Users\\me', {recursive: true})`, true},
		{`fs.rmSync("C:/Users", {recursive: true})`, true},
		{`shutil.rmtree('C:\\')`, true},
		{`shutil.rmtree('/')`, true},
		{`shutil.rmtree('/root')`, true},
		{"fs.rmSync(`/home/me`, {recursive: true})", true},
		{`rimraf.sync('/Users/me/')`, true},
		{`std::fs::remove_dir_all("/home/me")`, true},
		{`os.rmdir( '/home' )`, true},

		{`shutil.rmtree('build')`, false},
		{`shutil.rmtree('/home/me/proj/build')`, false},
		{`fs.rmSync('C:\\Users\\me\\proj\\dist', {recursive: true})`, false},
		{`shutil.rmtree(os.path.join(os.path.expanduser('~'), 'proj', 'build'))`, false},
		{`fs.rmSync('dist', {recursive: true})`, false},
		{`confirm('/home/me')`, false},
		{`print(os.path.expanduser('~'))`, false},
		{`shutil.rmtree(os.path.expanduser('~/proj/build'))`, false},
	} {
		call := &facts.Call{Contents: []facts.Content{{Scope: "inline", Text: tc.code}}}
		if got := s.Fires(r, call, env); got != tc.want {
			t.Errorf("%s: fires %v, want %v", tc.code, got, tc.want)
		}
	}
	// A content rule reads only code, never the text of a file being
	// written: an edit that mentions such a call is not running it.
	edit := &facts.Call{Contents: []facts.Content{{Scope: "edit", Text: `shutil.rmtree('/home/me')`}}}
	if s.Fires(r, edit, env) {
		t.Error("fires on an edit")
	}
}
