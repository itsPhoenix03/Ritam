package changecheck

import (
	"fmt"
	"strings"
	"testing"
)

// TestCheckURLs: the hosts and IPv4 addresses a file's added lines name
// that its removed lines did not are noted (info), one finding per file,
// without what a URL holds besides its host and port; a host kept, or
// only removed, is not.
func TestCheckURLs(t *testing.T) {
	var many strings.Builder
	for i := range 12 {
		fmt.Fprintf(&many, "u%d := \"https://h%02d.example.com/\"\n", i, i)
	}
	runCases(t, URLs{}, []checkCase{
		{name: "new hosts", files: files(add("client.go",
			"const api = \"https://api.example.com/v1?key=abc123\"\nconst b = \"http://bob:pw9@Evil.Example.net:8080/x\"\n")),
			want:  []string{"F1 CC-URLS info client.go:1"},
			says:  []string{"Names new network endpoints: api.example.com, evil.example.net:8080."},
			never: []string{"bob", "pw9", "key=", "abc123", "/v1", "const"}},
		{name: "IPv4 addresses", files: files(mod("deploy.sh", "x\n",
			"x\nssh root@10.0.0.1 -p 22\nping 999.1.1.1\ngo v1.2.3.4\n")),
			want: []string{"F1 CC-URLS info deploy.sh:2"}, says: []string{"Names new network endpoints: 10.0.0.1."}},
		{name: "a host kept", files: files(mod("a.go", "u := \"https://api.example.com/v1\"\n",
			"u := \"HTTPS://API.Example.com/v2\"\n"))},
		{name: "a host removed", files: files(mod("a.go", "u := \"https://api.example.com/v1\"\n", "u := \"\"\n"))},
		{name: "a host moved to another file", files: files(mod("a.go", "u := \"https://api.example.com\"\n", "\n"),
			add("b.go", "u := \"https://api.example.com\"\n")),
			want: []string{"F1 CC-URLS info b.go:1"}},
		{name: "many hosts", files: files(add("hosts.go", many.String()+"v := \"ftp://aaaaaaaaaabbbbbbbbbbcc.example\"\n")),
			want: []string{"F1 CC-URLS info hosts.go:1"},
			says: []string{"h09.example.com and 2 more, 1 with an unusual name."}},
	})
}
