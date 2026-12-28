package main

import (
	"flag"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var updateNotices = flag.Bool("update", false, "TestNotices writes THIRD-PARTY-NOTICES.txt anew")

const noticesFile = "../../THIRD-PARTY-NOTICES.txt"

// component is a module that is part of the program.
type component struct {
	name  string // and version
	files map[string]bool
}

// licenseFile finds the files that a component's license is in, or parts of
// it: some have code of others in them.
var licenseFile = regexp.MustCompile(`(?i)licen[cs]e|copying|notice`)

// notLicenses are files that name a license of something that is not in the
// program.
var notLicenses = []string{
	"modernc.org/memory/LICENSE-LOGO",         // a picture on its web page
	"modernc.org/sqlite/LICENSE-SQLITE_VEC",   // an extension that is not used
	"modernc.org/sqlite/LICENSE-3RD-PARTY.md", // the other components in this list, once more
}

// components lists what the released programs are made of.
func components(t *testing.T) []*component {
	t.Helper()
	found := map[string]*component{}
	for _, platform := range []string{"windows/amd64", "linux/amd64", "linux/arm64", "linux/arm", "darwin/arm64"} {
		system, processor, _ := strings.Cut(platform, "/")
		cmd := exec.Command("go", "list", "-deps", "-f", `{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}|{{$.Dir}}{{end}}{{end}}`, ".")
		cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+processor, "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			f := strings.Split(strings.TrimSpace(line), "|")
			if len(f) != 4 {
				continue // a package of Go's, or of this program
			}
			path, version, root, dir := f[0], f[1], f[2], f[3]
			c := found[path]
			if c == nil {
				c = &component{name: path + " " + version, files: map[string]bool{}}
				found[path] = c
			}
			// The package's own folder, and those it is in, up to the module's.
			for {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					rel, _ := filepath.Rel(root, filepath.Join(dir, e.Name()))
					if !e.IsDir() && licenseFile.MatchString(e.Name()) && !slices.Contains(notLicenses, path+"/"+filepath.ToSlash(rel)) {
						c.files[filepath.Join(dir, e.Name())] = true
					}
				}
				if len(dir) <= len(root) {
					break
				}
				dir = filepath.Dir(dir)
			}
		}
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	found[""] = &component{name: "The Go standard library", files: map[string]bool{filepath.Join(strings.TrimSpace(string(root)), "LICENSE"): true}}
	var out []*component
	for _, c := range found {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b *component) int { return strings.Compare(a.name, b.name) })
	return out
}

var (
	tag        = regexp.MustCompile(`(?s)<(head|style).*?</(head|style)>|<[^>]*>`)
	emptyLines = regexp.MustCompile(`\n{3,}`)
)

// licenseText reads such a file as plain text.
func licenseText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	if strings.HasSuffix(path, ".html") {
		s = html.UnescapeString(tag.ReplaceAllString(s, ""))
	}
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return emptyLines.ReplaceAllString(strings.Trim(strings.Join(lines, "\n"), "\n"), "\n\n")
}

// TestNotices: most licenses ask that their text goes with every copy of the
// program. The file with these texts goes into the Windows zip and the
// container image, so it has to name what the program is made of today.
func TestNotices(t *testing.T) {
	var texts []string
	users := map[string][]string{} // the components with a text
	for _, c := range components(t) {
		if len(c.files) == 0 {
			t.Errorf("%s has no license", c.name)
		}
		var files []string
		for f := range c.files {
			files = append(files, f)
		}
		slices.Sort(files)
		for _, f := range files {
			text := licenseText(t, f)
			if users[text] == nil {
				texts = append(texts, text)
			}
			if !slices.Contains(users[text], c.name) {
				users[text] = append(users[text], c.name)
			}
		}
	}
	var b strings.Builder
	b.WriteString("ebook_sync is made with the work of others. These are the components that are\n" +
		"part of the program, and their licenses.\n")
	line := strings.Repeat("=", 78)
	for _, text := range texts {
		fmt.Fprintf(&b, "\n%s\n%s\n%s\n\n%s\n", line, strings.Join(users[text], "\n"), line, text)
	}
	if *updateNotices {
		if err := os.WriteFile(noticesFile, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	have, err := os.ReadFile(noticesFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(have), "\r\n", "\n") != b.String() {
		t.Error("THIRD-PARTY-NOTICES.txt is out of date. Write it anew:\n\tgo test ./cmd/ebsync -run TestNotices -update")
	}
}
