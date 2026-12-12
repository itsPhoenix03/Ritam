package changecheck

import "testing"

// TestCheckDeps: each changed manifest or lock file is suspicious; go.mod,
// package.json, Cargo.toml and a .csproj have the dependencies they add,
// remove and change named; a lock file changed without its manifest says
// so; a package.json or .csproj whose dependencies did not change is no
// finding.
func TestCheckDeps(t *testing.T) {
	gomod := "module m\n\ngo 1.26\n\nrequire example.com/single v1.0.0\n\nrequire (\n\tgolang.org/x/sys v0.1.0\n" +
		"\tgithub.com/old/dep v1.2.3 // indirect\n)\n"
	gomod2 := "module m\n\ngo 1.26\n\nrequire example.com/single v1.0.0\n\nrequire (\n\tgolang.org/x/sys v0.2.0\n" +
		"\t\"github.com/new/dep\" v0.0.1\n)\n"
	pkg := func(deps, dev string) string {
		return "{\n  \"name\": \"a\",\n  \"dependencies\": {" + deps + "},\n  \"devDependencies\": {" + dev + "}\n}\n"
	}
	cargo := "[package]\nname = \"a\"\n\n[dependencies]\nserde = \"1.0\"\nrand = { version = \"0.8\" }\n\n" +
		"[target.'cfg(windows)'.dependencies]\nwinapi = \"0.3\"\n\n[dependencies.log]\nversion = \"0.4\"\n"
	cargo2 := "[package]\nname = \"a\"\n\n[dependencies]\nserde = \"1.0\"\nrand = { version = \"0.9\" }\n" +
		"tokio.version = \"1\"\ntokio.features = [\n  \"full\",\n]\n\n[target.'cfg(windows)'.dependencies]\n\n" +
		"[dependencies.log]\nversion = \"0.4\"\n"
	csproj := func(refs string) string {
		return "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <ItemGroup>\n" + refs + "  </ItemGroup>\n</Project>\n"
	}
	runCases(t, Deps{}, []checkCase{
		{name: "go.sum changed without go.mod", files: files(mod("go.sum", "a v1 h1:x\n", "a v1 h1:x\nb v1 h1:y\n")),
			want: []string{"F1 CC-DEPS suspicious go.sum:0 supply.lockfile-edit"},
			says: []string{"go.sum changed without go.mod."}},
		{name: "go.sum with go.mod", files: files(mod("go.mod", gomod, gomod2), mod("go.sum", "a\n", "b\n"),
			mod("sub/go.sum", "a\n", "b\n")),
			want: []string{"F1 CC-DEPS suspicious go.mod:0", "F2 CC-DEPS suspicious go.sum:0 supply.lockfile-edit",
				"F3 CC-DEPS suspicious sub/go.sum:0 supply.lockfile-edit"},
			says: []string{"Changes the modules go.mod requires: adds github.com/new/dep; removes github.com/old/dep; " +
				"changes golang.org/x/sys.", "A lock file changed, with go.mod.", "go.sum changed without go.mod."}},
		{name: "go.mod, its requirements as they were", files: files(mod("go.mod", gomod, gomod+"\nreplace a => ../a\n")),
			want: []string{"F1 CC-DEPS suspicious go.mod:0"}, says: []string{"the modules it requires did not"}},
		{name: "a new go.mod", files: files(add("tools/go.mod", gomod)),
			want: []string{"F1 CC-DEPS suspicious tools/go.mod:0"},
			says: []string{"adds example.com/single, github.com/old/dep, golang.org/x/sys."}},
		{name: "package.json dependencies", files: files(mod("package.json",
			pkg(`"react": "^18.0.0", "left-pad": "1.0.0"`, `"jest": "29"`),
			pkg(`"react": "^19.0.0", "lodash": "4.17.21"`, `"jest": "29", "@types/node": "20"`))),
			want: []string{"F1 CC-DEPS suspicious package.json:0"},
			says: []string{"Changes the dependencies of package.json: adds @types/node, lodash; removes left-pad; " +
				"changes react."}},
		{name: "package.json, a dependency moved to another section", files: files(mod("package.json",
			pkg(`"a": "1"`, ``), pkg(``, `"a": "1"`))),
			want: []string{"F1 CC-DEPS suspicious package.json:0"}, says: []string{"changes a."}},
		{name: "package.json overrides", files: files(mod("package.json", pkg(``, ``),
			"{\"name\": \"a\", \"overrides\": {\"x\": \"1\"}}\n")),
			want: []string{"F1 CC-DEPS suspicious package.json:0"}, says: []string{"adds overrides."}},
		{name: "package.json, its dependencies as they were", files: files(mod("package.json", pkg(`"a": "1"`, ``),
			"{\"name\": \"b\", \"scripts\": {\"x\": \"y\"}, \"dependencies\": {\"a\": \"1\"}}\n"))},
		{name: "package.json, not JSON", files: files(mod("package.json", pkg(``, ``), "{\n")),
			want: []string{"F1 CC-DEPS suspicious package.json:0"}, says: []string{"does not read as JSON"}},
		{name: "Cargo.toml", files: files(mod("Cargo.toml", cargo, cargo2)),
			want: []string{"F1 CC-DEPS suspicious Cargo.toml:0"},
			says: []string{"Changes the dependencies of Cargo.toml: adds tokio; removes winapi; changes rand."}},
		{name: "Cargo.toml, its dependencies as they were", files: files(mod("Cargo.toml", cargo,
			"# a comment\n"+cargo+"\n[features]\ndefault = []\n")),
			want: []string{"F1 CC-DEPS suspicious Cargo.toml:0"}, says: []string{"its dependencies did not"}},
		{name: "a .csproj's references", files: files(mod("src/App.csproj",
			csproj("    <PackageReference Include=\"Newtonsoft.Json\" Version=\"12.0.1\" />\n"+
				"    <PackageReference Include=\"Old.Lib\">\n      <Version>1.0</Version>\n    </PackageReference>\n"),
			csproj("    <PackageReference Include=\"Newtonsoft.Json\" Version=\"13.0.1\" />\n"+
				"    <PackageReference Include=\"Serilog\" Version=\"3.0.0\" />\n"))),
			want: []string{"F1 CC-DEPS suspicious src/App.csproj:0"},
			says: []string{"adds Serilog; removes Old.Lib; changes Newtonsoft.Json."}},
		{name: "a .csproj, its references as they were", files: files(mod("App.csproj",
			csproj("<PackageReference Include=\"A\" Version=\"1\" />\n"),
			"<!-- x -->\n"+csproj("<PackageReference  Include=\"A\"  Version=\"1\" />\n")))},
		{name: "other manifests and lock files", files: files(mod("requirements-dev.txt", "a\n", "b\n"),
			add("web/package-lock.json", "{}\n"), del("Gemfile.lock", "x\n"), mod("flake.lock", "a\n", "b\n")),
			want: []string{"F1 CC-DEPS suspicious Gemfile.lock:0",
				"F2 CC-DEPS suspicious flake.lock:0 supply.lockfile-edit", "F3 CC-DEPS suspicious requirements-dev.txt:0",
				"F4 CC-DEPS suspicious web/package-lock.json:0 supply.lockfile-edit"},
			says: []string{"Gemfile.lock changed without Gemfile.", "A lock file changed.", "A dependency manifest changed.",
				"package-lock.json changed without package.json."}},
		{name: "no copy kept", files: files(notKept("go.mod", gomod, false), notKept("Cargo.lock", "x", true)),
			want: []string{"F1 CC-DEPS suspicious Cargo.lock:0 supply.lockfile-edit", "F2 CC-DEPS suspicious go.mod:0"},
			says: []string{"Cargo.lock changed without Cargo.toml.", "its dependencies could not be compared: no copy"}},
		{name: "moved", files: files(ren("go.mod", "old/go.mod", gomod), ren("go.sum", "go.sum.bak", "x\n")),
			want: []string{"F1 CC-DEPS suspicious go.sum:0", "F2 CC-DEPS suspicious old/go.mod:0"},
			says: []string{"Moves a dependency manifest"}},
		{name: "names that are no names are counted, not shown", files: files(add("go.mod",
			"module m\nrequire (\n\t"+awsKey+".example/x v1\n\tevil.example/a;curl v1\n\tgood.example/b v1\n)\n")),
			want:  []string{"F1 CC-DEPS suspicious go.mod:0"},
			says:  []string{"adds good.example/b, 2 with an unusual name."},
			never: []string{awsKey, "curl"}},
		{name: "not manifests", files: files(mod("main.go", "a\n", "b\n"), add("docs/go.mod.md", "x\n"),
			chmod("go.mod", gomod, 0o644, 0o755))},
	})
}

// TestGoRequiresAndCargoDeps: the hand parsers read what the manifests'
// own tools would.
func TestGoRequiresAndCargoDeps(t *testing.T) {
	got := goRequires([]byte("module m\nrequire(\n a v1 // c\n)\nrequire\tb v2\n// require c v3\nrequire (\n)\n"))
	if len(got) != 2 || got["a"] != "v1" || got["b"] != "v2" {
		t.Errorf("go.mod: %v", got)
	}
	deps := cargoDeps([]byte("[workspace.dependencies]\nanyhow = \"1\"\n[dev-dependencies]\n\"quoted\" = \"1\"\n" +
		"[package.metadata]\nnot = \"a dep\"\n[target.\"x86_64.unknown\".build-dependencies]\ncc = \"1\"\n"))
	var names []string
	for n := range deps {
		names = append(names, n)
	}
	if want := []string{"anyhow", "cc", "quoted"}; nameList(names) != nameList(want) {
		t.Errorf("Cargo.toml: %v", deps)
	}
	if p := tomlKey(`target.'cfg(unix)'.dependencies`); len(p) != 3 || p[1] != "cfg(unix)" {
		t.Errorf("a quoted key part with dots: %q", p)
	}
}
