package noalloc

import (
	"os/exec"
	"strings"
	"testing"
)

// No package a program imports links Go's testing package, with or without
// the boundedstrict tag, except the helpers written for tests.
func TestNoProgramPackageLinksTesting(t *testing.T) {
	helpers := map[string]bool{
		"github.com/theconsensuslabs/noalloc/alloctest":                      true,
		"github.com/theconsensuslabs/noalloc/encoding/json/jsontest":         true,
		"github.com/theconsensuslabs/noalloc/encoding/json/internal/gentest": true,
	}
	for _, tags := range []string{"", "boundedstrict"} {
		out, err := exec.Command("go", "list", "-tags="+tags,
			"-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}", "./...").Output()
		if err != nil {
			t.Fatalf("go list -tags=%q: %v", tags, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			pkg, deps, _ := strings.Cut(line, " ")
			if helpers[pkg] {
				continue
			}
			for _, d := range strings.Fields(deps) {
				if d == "testing" {
					t.Errorf("with tags %q, %s links testing", tags, pkg)
				}
			}
		}
	}
}
