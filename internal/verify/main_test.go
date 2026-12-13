package verify

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helperArg marks this test binary started again as a scripted
// verification command.
const helperArg = "verify-helper"

// The tests run this test binary again as the verification command. The
// choice is made from the arguments alone, never from the environment: a
// verification command gets only the sandbox's environment, and a child
// that missed a variable must not run the whole suite again as a test
// binary would.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == helperArg {
		os.Exit(helper(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// helper runs a script, one step per argument, and returns the exit code:
//
//	out=TEXT          print TEXT and a line end
//	err=TEXT          print TEXT and a line end on standard error
//	red=TEXT          print TEXT in red, with terminal escape codes
//	cat=PATH          copy the file at PATH to standard output
//	spew=N            print N lines of 100 x's
//	lines=N           print N numbered lines
//	env=NAME          print NAME=its value, or NAME is unset
//	write=PATH=TEXT   write TEXT to the file PATH
//	flaky=PATH=N      count a run in the file PATH, and fail the first N
//	sleep=DURATION    wait
//	exit=CODE         end with CODE
func helper(steps []string) int {
	for _, step := range steps {
		verb, arg, _ := strings.Cut(step, "=")
		switch verb {
		case "out":
			fmt.Println(arg)
		case "err":
			fmt.Fprintln(os.Stderr, arg)
		case "red":
			fmt.Println("\x1b[31m" + arg + "\x1b[0m")
		case "cat":
			f, err := os.Open(arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 98
			}
			_, _ = io.Copy(os.Stdout, f)
			_ = f.Close()
		case "spew":
			n, _ := strconv.Atoi(arg)
			line := strings.Repeat("x", 99) + "\n"
			for range n {
				fmt.Print(line)
			}
		case "lines":
			n, _ := strconv.Atoi(arg)
			for i := range n {
				fmt.Printf("line %d of a build that goes on for a while\n", i)
			}
		case "env":
			if v, ok := os.LookupEnv(arg); ok {
				fmt.Println(arg + "=" + v)
			} else {
				fmt.Println(arg + " is unset")
			}
		case "write":
			p, text, _ := strings.Cut(arg, "=")
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 98
			}
		case "flaky":
			p, n, _ := strings.Cut(arg, "=")
			data, _ := os.ReadFile(p)
			count, _ := strconv.Atoi(string(data))
			count++
			_ = os.WriteFile(p, []byte(strconv.Itoa(count)), 0o600)
			if limit, _ := strconv.Atoi(n); count <= limit {
				fmt.Println("failing run", count)
				return 1
			}
			fmt.Println("passing run", count)
		case "sleep":
			d, _ := time.ParseDuration(arg)
			time.Sleep(d)
		case "exit":
			code, _ := strconv.Atoi(arg)
			return code
		default:
			fmt.Fprintf(os.Stderr, "verify helper: unknown step %q\n", step)
			return 99
		}
	}
	return 0
}
