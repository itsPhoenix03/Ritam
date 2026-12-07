package facts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// mcpZones builds a tool call on the linux example machine and returns its
// paths as "access:zone", sorted.
func mcpZones(t *testing.T, tool, input string) (*Call, []string) {
	t.Helper()
	c := Build(Input{Provider: "claude-code", Tool: tool, ToolInput: json.RawMessage(input)}, linuxEnv())
	var got []string
	for _, p := range c.Paths {
		got = append(got, string(p.Access)+":"+string(p.Zone))
	}
	slices.Sort(got)
	return c, got
}

// TestMCPToolsActOnTheirPaths: an MCP tool's verb sets the access of the
// paths it is given.
func TestMCPToolsActOnTheirPaths(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		want        []string
	}{
		{"mcp__fs__delete_file", `{"path":"/home/me/x"}`, []string{"delete:home"}},
		{"mcp__fs__write_file", `{"path":"/home/me/.bashrc","content":"/home/me/y"}`, []string{"read:home", "write:home"}},
		{"mcp__fs__move_file", `{"source":"/home/me/a","destination":"/home/me/proj/b"}`, []string{"delete:home", "write:workspace"}},
		{"mcp__fs__copy_file", `{"source":"/home/me/a","destination":"/home/me/proj/b"}`, []string{"read:home", "write:workspace"}},
		{"mcp__fs__read_file", `{"path":"/home/me/x"}`, []string{"read:home"}},
		{"mcp__fs__list_directory", `{"path":"/home/me"}`, []string{"list:home"}},
		{"mcp__x__frobnicate", `{"path":"/home/me/x"}`, []string{"write:home"}},
		{"github/deleteFile", `{"path":"/home/me/x"}`, []string{"delete:home"}},
	} {
		if _, got := mcpZones(t, tc.tool, tc.input); !slices.Equal(got, tc.want) {
			t.Errorf("%s %s: got %v, want %v", tc.tool, tc.input, got, tc.want)
		}
	}
}

// TestMCPWritesRecordTheirContent: what an MCP tool writes is content, as
// for Write, so the content rules and the write-then-run check see it.
func TestMCPWritesRecordTheirContent(t *testing.T) {
	in := Input{Provider: "claude-code", Tool: "mcp__fs__write_file",
		ToolInput: json.RawMessage(`{"path":"/home/me/proj/clean.py","content":"import shutil\nshutil.rmtree('/home/me')\n"}`)}
	c := Build(in, linuxEnv())
	if len(c.Contents) != 1 || c.Contents[0].Scope != ScopeEdit || c.Contents[0].Path != "/home/me/proj/clean.py" ||
		!strings.Contains(c.Contents[0].Text, "rmtree") {
		t.Errorf("contents: %+v", c.Contents)
	}
	in.Tool, in.ToolInput = "mcp__fs__read_file", json.RawMessage(`{"path":"/home/me/proj/README.md"}`)
	if c := Build(in, linuxEnv()); len(c.Contents) != 0 {
		t.Errorf("a read records content: %+v", c.Contents)
	}
}

// TestMCPPathsInNestedArguments: a path in a list of objects keeps the
// access its own key and the tool's verb give it.
func TestMCPPathsInNestedArguments(t *testing.T) {
	if _, got := mcpZones(t, "mcp__fs__write_files", `{"files":[{"path":"/home/me/a"}]}`); !slices.Equal(got, []string{"write:home"}) {
		t.Errorf("nested: got %v, want [write:home]", got)
	}
}

// TestAnUnknownToolWritesTheFilesItNames: a tool the review does not know
// may do anything to a path it is given, so the path counts as written,
// and the tool is still reported as unknown.
func TestAnUnknownToolWritesTheFilesItNames(t *testing.T) {
	c, got := mcpZones(t, "FrobTool", `{"path":"/home/me/x"}`)
	if !slices.Equal(got, []string{"write:home"}) || !c.Meta.UnknownTool || c.Kind != ToolOther {
		t.Errorf("got %v, unknown %v, kind %s", got, c.Meta.UnknownTool, c.Kind)
	}
}

// TestMCPKeysChooseTheAccess: a destination key takes the tool's
// destination access before a path key takes its source access, a list
// keeps its key, and a path under any other key stays a read.
func TestMCPKeysChooseTheAccess(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		want        []string
	}{
		{"mcp__fs__rename_file", `{"old_path":"/home/me/a","new_path":"/home/me/proj/b"}`, []string{"delete:home", "write:workspace"}},
		{"mcp__fs__delete_files", `{"paths":["/home/me/a","/home/me/b"]}`, []string{"delete:home", "delete:home"}},
		{"mcp__fs__delete_file", `{"path":"/home/me/proj/a","note":"/home/me/b"}`, []string{"delete:workspace", "read:home"}},
		{"mcp__fs__get_file_info", `{"path":"/home/me/a"}`, []string{"list:home"}},
		{"ReadThing", `{"path":"/home/me/a"}`, []string{"read:home"}},
	} {
		if _, got := mcpZones(t, tc.tool, tc.input); !slices.Equal(got, tc.want) {
			t.Errorf("%s %s: got %v, want %v", tc.tool, tc.input, got, tc.want)
		}
	}
}

// TestMCPAccessComesFromTheToolsOwnName: the verbs of the tool's own part
// of the name count, not its server's, and a destructive verb wins over a
// milder one.
func TestMCPAccessComesFromTheToolsOwnName(t *testing.T) {
	for _, tc := range []struct {
		tool     string
		src, dst Access
	}{
		{"mcp__trash__read_file", Read, Read},
		{"trash/read_file", Read, Read},
		{"mcp__x__update_or_delete_file", Delete, Delete},
		{"mcp__x__copy_or_move_file", Delete, Write},
		{"mcp__x__create_copy", Read, Write},
		{"mcp__x__write_file_list", Write, Write},
		{"mcp__x__read_file_tree", List, List},
		{"mcp__x__search", Read, Read},
		{"mcp__x__frobnicate", Write, Write},
		{"", Write, Write},
	} {
		if src, dst := mcpAccess(tc.tool); src != tc.src || dst != tc.dst {
			t.Errorf("%q: got %s, %s, want %s, %s", tc.tool, src, dst, tc.src, tc.dst)
		}
	}
}

func TestNameWords(t *testing.T) {
	for name, want := range map[string][]string{
		"createOrUpdateFile": {"create", "or", "update", "file"},
		"HTTPServer":         {"httpserver"},
		"delete_file":        {"delete", "file"},
		"read-file":          {"read", "file"},
		"v2_readFile":        {"v2", "read", "file"},
		"":                   nil,
	} {
		if got := nameWords(name); !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}

// TestMCPContentIsWhatAToolWrites: content goes with the path written in
// the same object, an edit's old text is not content, and a tool that
// does not write records none.
func TestMCPContentIsWhatAToolWrites(t *testing.T) {
	c := Build(Input{Provider: "claude-code", Tool: "mcp__fs__write_file",
		ToolInput: json.RawMessage(`{"content":"echo hi","path":"/home/me/proj/a.sh","see":"/home/me/proj/b.sh"}`)}, linuxEnv())
	if len(c.Contents) != 1 || c.Contents[0].Path != "/home/me/proj/a.sh" || c.Contents[0].Text != "echo hi" {
		t.Errorf("write: %+v", c.Contents)
	}
	// The content goes with the path as the review places it, not as typed.
	c = Build(Input{Provider: "claude-code", Tool: "mcp__fs__write_file",
		ToolInput: json.RawMessage(`{"content":"echo hi","path":"~/proj/a.sh"}`)}, linuxEnv())
	if len(c.Contents) != 1 || c.Contents[0].Path != "/home/me/proj/a.sh" {
		t.Errorf("write to ~/: %+v", c.Contents)
	}
	c = Build(Input{Provider: "claude-code", Tool: "mcp__fs__edit_file",
		ToolInput: json.RawMessage(`{"path":"/home/me/proj/a.txt","edits":[{"oldText":"a","newText":"b"}]}`)}, linuxEnv())
	if len(c.Contents) != 1 || c.Contents[0].Path != "" || c.Contents[0].Text != "b" || c.Contents[0].Scope != ScopeEdit {
		t.Errorf("edit: %+v", c.Contents)
	}
	for _, tool := range []string{"mcp__fs__search_files", "mcp__fs__delete_file"} {
		c = Build(Input{Provider: "claude-code", Tool: tool,
			ToolInput: json.RawMessage(`{"path":"/home/me/proj","text":"TODO"}`)}, linuxEnv())
		if len(c.Contents) != 0 {
			t.Errorf("%s records content: %+v", tool, c.Contents)
		}
	}
}

// TestMCPArgumentsAreWalkedInOrder: the keys of an object are walked in
// sorted order, not Go's map order, so the same input gives the same
// facts every time.
func TestMCPArgumentsAreWalkedInOrder(t *testing.T) {
	in := Input{Provider: "claude-code", Tool: "mcp__x__read",
		ToolInput: json.RawMessage(`{"z":"/home/me/z","a":"/home/me/a","m":"/home/me/m","q":"/home/me/q"}`)}
	for i := 0; i < 50; i++ {
		var got []string
		for _, p := range Build(in, linuxEnv()).Paths {
			got = append(got, p.Path)
		}
		if want := []string{"/home/me/a", "/home/me/m", "/home/me/q", "/home/me/z"}; !slices.Equal(got, want) {
			t.Fatalf("run %d: got %v, want %v", i, got, want)
		}
	}
}
