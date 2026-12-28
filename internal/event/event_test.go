package event

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestIDsAreUniqueAndDocumented(t *testing.T) {
	code, err := os.ReadFile("event.go")
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile("../../docs/troubleshooting.md")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`"(MD\d{4})"`).FindAllStringSubmatch(string(code), -1) {
		if seen[m[1]] {
			t.Errorf("%s is used twice", m[1])
		}
		seen[m[1]] = true
		if !strings.Contains(string(guide), "| "+m[1]+" |") {
			t.Errorf("%s is missing in docs/troubleshooting.md", m[1])
		}
	}
	if len(seen) == 0 {
		t.Error("no IDs found")
	}
}

func TestShow(t *testing.T) {
	if got := Show("Not writable.", FolderNotWritable); got != "Not writable. (MD3002)" {
		t.Error(got)
	}
	if got := Show("Choose a folder.", FolderNotChosen); got != "Choose a folder." {
		t.Error(got)
	}
}
