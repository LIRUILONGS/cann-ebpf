// Package policy holds repository-wide invariants that must not regress.
//
// The first such invariant is that this repository is public and its docs/ tree
// is published as a website, so real infrastructure identifiers must never be
// committed. This test is the enforcement: it fails on the exact strings that
// were leaked once, instead of relying on somebody remembering to look.
package policy

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// forbidden matches the identifiers that must not appear in a public repository.
//
// The values are stored hex-encoded on purpose: a security check that hardcodes
// the secret it looks for republishes that secret. Decoding keeps the guard while
// leaving no literal identifier in the file.
var forbidden = []struct {
	name string
	re   *regexp.Regexp
}{
	{"public IP", mustRegex("33362e3133372e39302e3832")},
	{"hostname", mustRegex("626d732d3834383635373538")},
	{"container name", mustRegex("6f72696e6665722d63616e6e393230")},
	{"container name", mustRegex("646565707365656b2d76342d666c6173682d38393035")},
	// ssh to a real IPv4 address; placeholders such as root@<TARGET_IP> do not match.
	{"ssh to a real IP", regexp.MustCompile(`ssh\s+root@\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}`)},
}

func mustRegex(encoded string) *regexp.Regexp {
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		panic(err)
	}
	return regexp.MustCompile(regexp.QuoteMeta(string(raw)))
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

func TestNoInfrastructureIdentifiersInRepo(t *testing.T) {
	root := repoRoot(t)
	// Scan what would actually be published: files tracked by git. Untracked
	// notes on a developer machine are not in the repository and never reach
	// Pages, so failing on them would only teach people to bypass the check.
	listing, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("git ls-files unavailable (%v); skipping the tracked-file scan", err)
	}
	var hits []string
	for _, rel := range strings.Split(string(listing), "\x00") {
		if rel == "" {
			continue
		}
		switch strings.ToLower(filepath.Ext(rel)) {
		case ".go", ".md", ".yaml", ".yml", ".json", ".html", ".sh", ".ps1", ".py", ".c", ".h", ".txt", ".mod":
		default:
			continue // binaries and unknown extensions are not documentation
		}
		if strings.HasSuffix(rel, "nosecrets_test.go") {
			continue // this file necessarily contains the patterns
		}
		data, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if readErr != nil {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, f := range forbidden {
				if f.re.MatchString(line) {
					hits = append(hits, rel+":"+itoa(i+1)+": "+f.name+" -> "+strings.TrimSpace(line))
				}
			}
		}
	}
	if len(hits) > 0 {
		t.Fatalf("infrastructure identifiers must not be committed (public repo + Pages):\n  %s",
			strings.Join(hits, "\n  "))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
