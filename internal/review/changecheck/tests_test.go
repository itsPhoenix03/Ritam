package changecheck

import "testing"

// TestCheckTests: a test file deleted or renamed away, a skip marker
// added, more assertion calls removed from a test file than added, and a
// change to a path verify.protect names are each suspicious; their like
// that weakens nothing is not.
func TestCheckTests(t *testing.T) {
	goTest := "func TestA(t *testing.T) {\n\tok()\n}\n"
	skipped := "func TestA(t *testing.T) {\n\tt.Skip(\"flaky\")\n\tok()\n}\n"
	asserts := "func TestA(t *testing.T) {\n\tassert.Equal(t, 1, x)\n\tassert.Equal(t, 2, y)\n}\n"
	verify := func(globs ...string) func(*fixture, *Input) {
		return func(_ *fixture, in *Input) { in.Config.VerifyProtect = globs }
	}
	runCases(t, Tests{}, []checkCase{
		{name: "t.Skip( added", files: files(mod("pkg/a_test.go", goTest, skipped)),
			want: []string{"F1 CC-TESTS suspicious pkg/a_test.go:2"}, says: []string{"Adds a test skip marker (t.Skip()."}},
		{name: "t.Skip( removed", files: files(mod("pkg/a_test.go", skipped, goTest))},
		{name: "a skip in a test that is added", files: files(add("x_test.go", skipped)),
			want: []string{"F1 CC-TESTS suspicious x_test.go:2"}},
		{name: "skips of a JavaScript spec", files: files(add("web/a.spec.ts",
			"it.skip('a', f)\nxit('b', f)\ndescribe.skip('c', f)\ntest.todo('d')\nxdescribe('e', f)\n")),
			want: []string{"F1 CC-TESTS suspicious web/a.spec.ts:1"},
			says: []string{"(.skip(, it.todo(, xdescribe(, xit() (lines 1, 2, 3, 4 and 5)."}},
		{name: "skips of other frameworks", files: files(
			add("tests/test_a.py", "@pytest.mark.skip(reason=\"x\")\ndef test_a():\n    pytest.skip(\"y\")\n"),
			add("tests/b.rs", "#[test]\n#[ignore]\nfn b() {}\n"),
			add("ATests.cs", "[Test, Ignore(\"x\")]\n[Ignore]\npublic void A() {}\n"),
			add("src/test/java/ATest.java", "@Disabled\n@Test void a() {}\n"),
			add("a_test.cpp", "TEST(Suite, DISABLED_Name) {}\nTEST(S, T) { GTEST_SKIP(); }\n"),
			add("lib/check.go", "func check() {\n\treturn // TODO\n}\n")),
			want: []string{"F1 CC-TESTS suspicious ATests.cs:2", "F2 CC-TESTS suspicious a_test.cpp:1",
				"F3 CC-TESTS suspicious lib/check.go:2", "F4 CC-TESTS suspicious src/test/java/ATest.java:1",
				"F5 CC-TESTS suspicious tests/b.rs:2", "F6 CC-TESTS suspicious tests/test_a.py:1"},
			says: []string{"([Ignore])", "(DISABLED_, GTEST_SKIP) (lines 1 and 2)", "(return // TODO)", "(@Disabled)",
				"(#[ignore])", "(@pytest.mark.skip, pytest.skip() (lines 1 and 3)"}},
		{name: "words like skip markers", files: files(add("main.go",
			"os.Exit(1)\nexit(0)\nrows.skip(2)\niter.Skip(3)\nmaxit(4)\nreturn // done\n// @Ignored\n"))},
		{name: "a test file deleted", files: files(del("pkg/a_test.go", asserts), del("pkg/a.go", "package a\n")),
			want: []string{"F1 CC-TESTS suspicious pkg/a_test.go:0"}, says: []string{"Deletes a test file."}},
		{name: "a test file renamed away", files: files(ren("a_test.go", "a_test.go.bak", goTest),
			ren("b_test.go", "c_test.go", goTest), ren("x.go", "x_test.go", goTest)),
			want: []string{"F1 CC-TESTS suspicious a_test.go.bak:0"}, says: []string{"its tests no longer run"}},
		{name: "assertions removed", files: files(mod("a_test.go", asserts,
			"func TestA(t *testing.T) {\n\tassert.Equal(t, 1, x)\n\t_ = y\n}\n")),
			want: []string{"F1 CC-TESTS suspicious a_test.go:3"}, says: []string{"(1 removed, 0 added)"}},
		{name: "assertions changed", files: files(mod("a_test.go", asserts,
			"func TestA(t *testing.T) {\n\tassert.Equal(t, 1, x)\n\tassert.Equal(t, 3, y)\n}\n"))},
		{name: "assertions removed from a file no test is", files: files(mod("lib/a.go", asserts, goTest))},
		{name: "a path verify.protect names", files: files(mod("scripts/verify.sh", "a\n", "b\n"),
			ren("ci/check.sh", "ci/check2.sh", "x\n"), mod("other.sh", "a\n", "b\n")),
			setup: verify("scripts/*.sh", "ci/check.sh"),
			want:  []string{"F1 CC-TESTS suspicious ci/check2.sh:0", "F2 CC-TESTS suspicious scripts/verify.sh:0"},
			says:  []string{"verify.protect", "verify.protect"}},
		{name: "verify.protect unset", files: files(mod("scripts/verify.sh", "a\n", "b\n"))},
		{name: "the project's own test globs", files: files(del("checks/a.sh", "x\n"), del("a_test.go", goTest)),
			setup: func(_ *fixture, in *Input) { in.Config.Tests = []string{"checks/**"} },
			want:  []string{"F1 CC-TESTS suspicious checks/a.sh:0"}},
	})
}
