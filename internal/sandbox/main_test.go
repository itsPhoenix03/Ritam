package sandbox

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The tests run this test binary again as the shell a sandboxed command
// runs in. The choice is made from the arguments alone, the shapes ritam
// gives bash and pwsh, never from the environment: a sandboxed command gets
// only the profile's environment, and a child that missed a variable must
// not run the whole suite again as a test binary would.
func TestMain(m *testing.M) {
	if len(os.Args) == 5 && (os.Args[1] == "--noprofile" || os.Args[1] == "-NoProfile") {
		os.Exit(fakeShell(os.Args[4]))
	}
	os.Exit(m.Run())
}

// fakeShell runs one command of a tiny language, enough for the tests to
// see what a sandboxed command saw and to make it end as they need.
func fakeShell(command string) int {
	verb, rest, _ := strings.Cut(command, " ")
	switch verb {
	case "echo":
		fmt.Println(rest)
	case "printf":
		fmt.Print(rest)
	case "repeat":
		count, text, _ := strings.Cut(rest, " ")
		n, _ := strconv.Atoi(count)
		fmt.Print(strings.Repeat(text, n))
	case "stderr":
		fmt.Fprint(os.Stderr, rest)
	case "env":
		fmt.Println(os.Getenv(rest))
	case "environ":
		for _, kv := range os.Environ() {
			fmt.Println(kv)
		}
	case "pwd":
		wd, _ := os.Getwd()
		fmt.Println(wd)
	case "stdin":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "touch":
		_ = os.WriteFile(rest, nil, 0o600)
	case "hang":
		time.Sleep(30 * time.Second)
	case "exit":
		n, _ := strconv.Atoi(rest)
		return n
	default:
		if code, ok := platformVerb(verb, rest); ok {
			return code
		}
		fmt.Fprintf(os.Stderr, "fake shell: unknown command %q\n", command)
		return 99
	}
	return 0
}
