package server

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestOpenAPI_CoversEveryRoute keeps api/openapi.yaml honest: every route the
// REST engine registers must be documented, and every documented operation
// must exist.
func TestOpenAPI_CoversEveryRoute(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(raw)
	paths := spec[strings.Index(spec, "\npaths:\n"):strings.Index(spec, "\ncomponents:\n")]

	documented := map[string]bool{}
	var current string
	pathLine := regexp.MustCompile(`^ {2}(/[^:]*):$`)
	methodLine := regexp.MustCompile(`^ {4}(get|post|put|delete|patch):$`)
	for _, line := range strings.Split(paths, "\n") {
		if m := pathLine.FindStringSubmatch(line); m != nil {
			current = m[1]
		} else if m := methodLine.FindStringSubmatch(line); m != nil {
			documented[strings.ToUpper(m[1])+" "+current] = true
		}
	}

	_, rest := newTestServer(t)
	registered := map[string]bool{}
	param := regexp.MustCompile(`:([A-Za-z_]+)`)
	for _, r := range rest.Engine().Routes() {
		registered[r.Method+" "+param.ReplaceAllString(r.Path, "{$1}")] = true
	}

	var missing, stale []string
	for route := range registered {
		if !documented[route] {
			missing = append(missing, route)
		}
	}
	for route := range documented {
		if !registered[route] {
			stale = append(stale, route)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 || len(stale) > 0 {
		t.Fatalf("api/openapi.yaml is out of date\nundocumented routes: %v\ndocumented but not served: %v", missing, stale)
	}
}
