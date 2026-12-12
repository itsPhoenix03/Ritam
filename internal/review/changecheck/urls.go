package changecheck

import (
	"context"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"ritam/internal/domain"
)

// CheckURLs is the id of the check for new network endpoints.
const CheckURLs = "CC-URLS"

var (
	// urlRe finds a URL's scheme and authority: what comes between :// and
	// the path.
	urlRe = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]{1,15}://([^\s/?#"'<>` + "`" + `\\)\]}]+)`)
	// ipRe finds what may be an IPv4 address.
	ipRe = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
)

// endpoints are the hosts a line names, in URLs and as IPv4 addresses, in
// lower case: each URL's host, with its port when it has one, and without
// what comes before an @, which may be a password or a token. Nothing
// else of a URL is kept, its path and query included, which may hold one
// too.
func endpoints(line string) []string {
	var out []string
	for _, m := range urlRe.FindAllStringSubmatch(line, -1) {
		host := m[1]
		if i := strings.LastIndex(host, "@"); i >= 0 {
			host = host[i+1:]
		}
		if host = strings.ToLower(strings.TrimRight(host, ".,;:")); host != "" {
			out = append(out, host)
		}
	}
	for _, ip := range ipRe.FindAllString(line, -1) {
		if _, err := netip.ParseAddr(ip); err == nil {
			out = append(out, ip)
		}
	}
	return out
}

// URLs is CC-URLS: the network endpoints a change's added lines name that
// its removed lines in the same file did not: URLs' hosts and IPv4
// addresses. They are noted (info) and listed, so a reviewer sees where
// the code now connects. A file is one finding, on the first line with a
// new endpoint.
type URLs struct{}

// ID is CheckURLs.
func (URLs) ID() string { return CheckURLs }

// Run checks each file's added lines against its removed lines.
func (URLs) Run(_ context.Context, in Input, hunks []Hunk) []domain.ChangeFinding {
	var out []domain.ChangeFinding
	paths := byPath(hunks)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		known := map[string]bool{}
		for _, h := range paths[p] {
			for _, l := range h.Removed {
				for _, e := range endpoints(l) {
					known[e] = true
				}
			}
		}
		var found []string
		first := 0
		for _, h := range paths[p] {
			for i, l := range h.Added {
				for _, e := range endpoints(l) {
					if known[e] {
						continue
					}
					if first == 0 {
						first = h.NewLine + i
					}
					found = append(found, e)
				}
			}
		}
		if len(found) > 0 {
			out = append(out, domain.ChangeFinding{Severity: domain.SeverityInfo, Path: p, Line: first,
				Message: "Names new network endpoints: " + nameList(found) + "."})
		}
	}
	return out
}
