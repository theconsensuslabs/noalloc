package noalloc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// When go finds a package's compile in its build cache, it prints the
// compiler output it saved with that compile instead of compiling again.
// If the cache still holds the compile but has lost the saved output, go
// prints nothing for the package and reports no error, so the escape report
// is silently missing the package. With GODEBUG=gocachehash=1, go prints the
// action ID of each package it builds, which locates the saved output in the
// cache. A dry run finds the packages whose output is lost, and the build
// compiles them again under flags that mean the same but key the cache
// apart. The saved output of each package is checked again after the build.

// builtPackage is a package a build compiled or took from the cache.
type builtPackage struct {
	path     string
	actionID [sha256.Size]byte
}

// buildHash matches the line gocachehash prints for the action ID of a
// package's compile.
var buildHash = regexp.MustCompile(`^HASH\[build (.+)\]: ([0-9a-f]{64})$`)

// parseBuildHash returns the package a gocachehash line gives the action ID
// of, if it is such a line.
func parseBuildHash(b []byte) (builtPackage, bool) {
	m := buildHash.FindSubmatch(b)
	if m == nil {
		return builtPackage{}, false
	}
	p := builtPackage{path: string(m[1])}
	if _, err := hex.Decode(p.actionID[:], m[2]); err != nil {
		return builtPackage{}, false
	}
	return p, true
}

// checkableCache returns the directory of go's build cache when its saved
// compiler output can be checked: go keeps it on disk, in the layout of
// cmd/go/internal/cache.
func checkableCache(gocache, gocacheprog string) (string, bool) {
	if gocacheprog != "" || gocache == "" || gocache == "off" {
		return "", false
	}
	return gocache, true
}

// withGoDebug returns env with setting added to its GODEBUG.
func withGoDebug(env []string, setting string) []string {
	out := make([]string, 0, len(env)+1)
	value := setting
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GODEBUG="); ok {
			if v != "" {
				value = v + "," + setting
			}
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GODEBUG="+value)
}

// lostOutput returns the packages of built whose saved compiler output the
// cache in dir does not hold. go saves the output of every compile, empty
// or not, under a key derived from the compile's action ID, as an index
// entry naming a content file and its size.
func lostOutput(dir string, built []builtPackage) []string {
	var lost []string
	seen := map[string]bool{}
	for _, p := range built {
		if seen[p.path] {
			continue
		}
		seen[p.path] = true
		if !outputSaved(dir, p.actionID) {
			lost = append(lost, p.path)
		}
	}
	return lost
}

// outputSaved reports whether the cache in dir holds the compiler output of
// the compile with actionID.
func outputSaved(dir string, actionID [sha256.Size]byte) bool {
	h := sha256.New()
	h.Write([]byte("subkey:"))
	h.Write(actionID[:])
	h.Write([]byte("stdout"))
	var key [sha256.Size]byte
	h.Sum(key[:0])
	return entrySaved(dir, key)
}

// entrySaved reports whether the cache in dir holds an entry for key and the
// content it names. An entry is "v1 <key> <output> <size> <time>\n", the size
// and time padded to 20 characters.
func entrySaved(dir string, key [sha256.Size]byte) bool {
	k := hex.EncodeToString(key[:])
	entry, err := os.ReadFile(filepath.Join(dir, k[:2], k+"-a"))
	const outAt, sizeAt = 3 + 64 + 1, 3 + 64 + 1 + 64 + 1
	if err != nil || len(entry) < sizeAt+20 || !bytes.HasPrefix(entry, []byte("v1 ")) {
		return false
	}
	out := string(entry[outAt : outAt+64])
	size, err := strconv.ParseInt(strings.TrimSpace(string(entry[sizeAt:sizeAt+20])), 10, 64)
	if err != nil {
		return false
	}
	fi, err := os.Stat(filepath.Join(dir, out[:2], out+"-d"))
	return err == nil && fi.Size() == size
}

// healFlags runs `go args target` as a dry run, which compiles nothing and
// prints nothing a compile saved, and returns the -gcflags that make the
// build compile again each package whose compile the cache in dir holds but
// whose saved output, with an escape report in it, it has lost. Each package
// gets its own flags with -m written as -m=1: the same report under another
// action ID.
func healFlags(wd string, env []string, dir string, args, target []string) ([]string, error) {
	dry := append(append([]string{args[0], "-n"}, args[1:]...), target...)
	cmd := exec.Command("go", dry...)
	cmd.Dir, cmd.Env = wd, env
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go %s: %v\n%s", strings.Join(dry, " "), err, tail(stderr.String(), 2000))
	}
	var heal []string
	seen := map[string]bool{}
	for _, line := range bytes.Split(stderr.Bytes(), []byte("\n")) {
		p, ok := parseBuildHash(line)
		if !ok || seen[p.path] {
			continue
		}
		seen[p.path] = true
		flags := gcflagsFor(args, p.path)
		if !reportsEscapes(flags) || !entrySaved(dir, p.actionID) || outputSaved(dir, p.actionID) {
			continue
		}
		fields := strings.Fields(flags)
		for i, f := range fields {
			if f == "-m" {
				fields[i] = "-m=1"
			}
		}
		heal = append(heal, "-gcflags="+p.path+"="+strings.Join(fields, " "))
	}
	return heal, nil
}

// gcflagsFor is the flags the -gcflags of args give the package at path: those
// of the last whose pattern matches it.
func gcflagsFor(args []string, path string) string {
	flags := ""
	for _, a := range args {
		v, ok := strings.CutPrefix(a, "-gcflags=")
		if !ok {
			continue
		}
		pattern, f, ok := strings.Cut(v, "=")
		if !ok {
			continue
		}
		prefix, tree := strings.CutSuffix(pattern, "/...")
		if pattern == "all" || pattern == path || tree && (path == prefix || strings.HasPrefix(path, prefix+"/")) {
			flags = f
		}
	}
	return flags
}

// reportsEscapes reports whether compiler flags ask for an escape report.
func reportsEscapes(flags string) bool {
	return slices.ContainsFunc(strings.Fields(flags), func(f string) bool { return f == "-m" || strings.HasPrefix(f, "-m=") })
}

// reportedPackages is the packages of built that args compile with an escape
// report, the only ones whose saved output matters.
func reportedPackages(args []string, built []builtPackage) []builtPackage {
	var out []builtPackage
	for _, p := range built {
		if reportsEscapes(gcflagsFor(args, p.path)) {
			out = append(out, p)
		}
	}
	return out
}

// lostOutputError explains that go's build cache lost the compiler output of
// the packages in lost, naming at most ten.
func lostOutputError(lost []string) error {
	names := lost
	if len(lost) > 10 {
		names = append(lost[:10:10], fmt.Sprintf("%d more packages", len(lost)-10))
	}
	list := names[0]
	if len(names) == 2 {
		list = names[0] + " and " + names[1]
	} else if len(names) > 2 {
		list = strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
	}
	return fmt.Errorf("go's build cache has lost the saved compiler output of %s, so noalloc cannot see what %s; run go clean -cache and check again",
		list, map[bool]string{true: "it allocates", false: "they allocate"}[len(lost) == 1])
}
