package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The sandbox tests run this test binary again, as ritam running
// `sandbox exec` and as the bash that ritam starts for the command. The
// choice is made from the arguments alone, never from the environment: the
// sandboxed command gets only its profile's environment, and a child that
// missed a variable must not run the whole suite again.
func TestMain(m *testing.M) {
	if len(os.Args) == 5 && os.Args[1] == "--noprofile" && os.Args[3] == "-c" {
		// The only command the tests give it is echo.
		fmt.Println(strings.TrimPrefix(os.Args[4], "echo "))
		os.Exit(0)
	}
	if len(os.Args) > 2 && os.Args[1] == "sandbox" && os.Args[2] == "exec" {
		main()
	}
	os.Exit(m.Run())
}
