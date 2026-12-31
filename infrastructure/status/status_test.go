// Package status holds the test of the README's status table (P2-1, docs/p2-1-status.md): every part has one row, the
// rows are well-formed, no other document keeps a status of its own, and no link in the documents is broken.
package status

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const header = "| Part | What it gives | Status | Still open | Checked by |"

var (
	rowID     = regexp.MustCompile(`^\[([^\]]+)\]\(([^)]+)\)$`)
	docTitle  = regexp.MustCompile(`^# (?:Phase (\d+)|(P\d+-\d+))\b`)
	milestone = regexp.MustCompile(`^## .*\((\d+\.\d+)[,)]`)
	ownStatus = regexp.MustCompile(`(?i)^(\W*(status|done|complete)\W*:|.*\bphase [\d.]+ is (complete|done)|.*\*\*[^*]*\b(are|is) (complete|done)\b)`)
	code      = regexp.MustCompile("`([^`]+)`")
	link      = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	target    = regexp.MustCompile(`(?m)^([a-z0-9-]+):`)
)

// files are the documents by path from the repository's root, with "/".
type files map[string]string

func repository(t *testing.T) files {
	t.Helper()
	root := filepath.Join("..", "..")
	out := files{}
	add := func(p string) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = string(b)
	}
	add(filepath.Join(root, "README.md"))
	add(filepath.Join(root, "Makefile"))
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".md") {
			add(p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func onDisk(p string) bool {
	_, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(p)))
	return err == nil
}

func TestStatusTable(t *testing.T) {
	for _, p := range statusProblems(repository(t), onDisk) {
		t.Error(p)
	}
}

func TestLinks(t *testing.T) {
	for _, p := range linkProblems(repository(t), onDisk) {
		t.Error(p)
	}
}

func statusProblems(fs files, exists func(string) bool) []string {
	var out []string
	bad := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }

	readme := fs["README.md"]
	if n := strings.Count(readme, header); n != 1 {
		bad("README.md: %d tables with the header %q, want 1", n, header)
		return out
	}
	targets := map[string]bool{}
	for _, m := range target.FindAllStringSubmatch(fs["Makefile"], -1) {
		targets[m[1]] = true
	}
	rows := map[string]string{} // ID → document
	_, table, _ := strings.Cut(readme, header+"\n")
	for i, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "|") {
			break
		}
		if i == 0 {
			continue // |---|
		}
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		if len(cells) != 5 {
			bad("README.md: %d cells instead of 5: %s", len(cells), line)
			continue
		}
		m := rowID.FindStringSubmatch(cells[0])
		if m == nil {
			bad("README.md: the part is not a link to its document: %s", cells[0])
			continue
		}
		id := m[1]
		doc, _, _ := strings.Cut(m[2], "#")
		if _, twice := rows[id]; twice {
			bad("README.md: %s has two rows", id)
		}
		rows[id] = doc
		if cells[1] == "" || cells[1] == "–" {
			bad("README.md: %s does not say what it gives", id)
		}
		status, open, checked := cells[2], cells[3], cells[4]
		switch status {
		case "Done":
			if open != "–" {
				bad("README.md: %s is Done, but something is open: %s", id, open)
			}
		case "Partly", "Planned":
			if open == "–" || open == "" {
				bad("README.md: %s is %s, but does not say what is open", id, status)
			}
		default:
			bad("README.md: %s has the status %q; use Done, Partly or Planned", id, status)
		}
		names := code.FindAllStringSubmatch(checked, -1)
		if status != "Planned" && len(names) == 0 {
			bad("README.md: %s is %s, but does not say what checks it", id, status)
		}
		for _, n := range names {
			if name, ok := strings.CutPrefix(n[1], "make "); ok && !targets[name] {
				bad("README.md: %s is checked by `make %s`, which the Makefile does not have", id, name)
			} else if !ok && !exists(n[1]) {
				bad("README.md: %s is checked by `%s`, which does not exist", id, n[1])
			}
		}
	}

	for _, path := range slices.Sorted(maps.Keys(fs)) {
		if filepath.ToSlash(filepath.Dir(path)) != "docs" {
			continue // specifications, guides and results have no status
		}
		lines := strings.Split(fs[path], "\n")
		title := docTitle.FindStringSubmatch(lines[0])
		if title == nil {
			if !strings.Contains(readme, "("+path+")") {
				bad("%s: neither a part (\"# Phase 1\", \"# P0-1\") nor linked in README.md", path)
			}
			continue
		}
		id := title[1] + title[2]
		parts := map[string]bool{}
		for row, doc := range rows {
			if doc == path {
				parts[row] = true
			}
		}
		// A phase has one row, or one per milestone.
		if !parts[id] && !slices.ContainsFunc(slices.Collect(maps.Keys(parts)), func(p string) bool { return strings.HasPrefix(p, id+".") }) {
			bad("README.md: no row for %s (%s)", id, path)
			continue
		}
		intro, fenced := true, false
		for n, l := range lines {
			if strings.HasPrefix(l, "```") {
				fenced = !fenced
			}
			if fenced {
				continue
			}
			if strings.HasPrefix(l, "## ") {
				intro = false
				if m := milestone.FindStringSubmatch(l); m != nil && !parts[id] && !parts[m[1]] {
					bad("README.md: no row for %s (%s:%d)", m[1], path, n+1)
				}
			}
			if intro && ownStatus.MatchString(l) {
				bad("%s:%d: a status of its own; it belongs into the table in README.md: %s", path, n+1, l)
			}
		}
	}
	return out
}

// linkProblems finds relative links to files or headings that do not exist.
func linkProblems(fs files, exists func(string) bool) []string {
	var out []string
	for _, path := range slices.Sorted(maps.Keys(fs)) {
		if !strings.HasSuffix(path, ".md") {
			continue
		}
		text := withoutCode(fs[path])
		for _, m := range link.FindAllStringSubmatch(text, -1) {
			if strings.Contains(m[1], ":") {
				continue // a web address
			}
			file, anchor, _ := strings.Cut(m[1], "#")
			to := path
			if file != "" {
				to = filepath.ToSlash(filepath.Join(filepath.Dir(path), file))
				if !exists(to) {
					out = append(out, fmt.Sprintf("%s: %s does not exist", path, m[1]))
					continue
				}
			}
			if doc, ok := fs[to]; ok && anchor != "" && !anchors(doc)[anchor] {
				out = append(out, fmt.Sprintf("%s: no heading for %s", path, m[1]))
			}
		}
	}
	return out
}

// withoutCode drops fenced blocks and inline code, whose brackets are no links.
func withoutCode(s string) string {
	var b strings.Builder
	fenced := false
	for l := range strings.Lines(s) {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		} else if !fenced {
			b.WriteString(code.ReplaceAllString(l, ""))
		}
	}
	return b.String()
}

var notInAnchor = regexp.MustCompile(`[^\p{L}\p{N}\p{M}_\- ]`)

// anchors are the names GitHub gives a document's headings.
func anchors(doc string) map[string]bool {
	out := map[string]bool{}
	fenced := false
	for l := range strings.Lines(doc) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "```") {
			fenced = !fenced
		}
		h := strings.TrimLeft(l, "#")
		if fenced || h == l || !strings.HasPrefix(h, " ") {
			continue
		}
		h = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`).ReplaceAllString(h, "$1")
		a := strings.ReplaceAll(notInAnchor.ReplaceAllString(strings.ToLower(strings.TrimSpace(h)), ""), " ", "-")
		name := a
		for i := 1; out[name]; i++ {
			name = fmt.Sprintf("%s-%d", a, i)
		}
		out[name] = true
	}
	return out
}

// A check that accepts everything would look the same in CI, so each rule is tried with a mistake.
func TestMistakesAreFound(t *testing.T) {
	good := func() files {
		return files{
			"Makefile": "test-unit:\n\tgo test\n",
			"README.md": header + "\n|---|---|---|---|---|\n" +
				"| [1](docs/phase-1.md) | Events | Done | – | `make test-unit` |\n" +
				"| [2.1](docs/phase-2.md#first-21) | Reports | Partly | A test with people | `make test-unit` |\n" +
				"| [P0-1](docs/p0-x.md) | Accounts | Done | – | `run.sh` |\n\n[notes](docs/notes.md)\n",
			"docs/phase-1.md": "# Phase 1 — events\n\n## Tests (1.1)\n",
			"docs/phase-2.md": "# Phase 2: reports\n\nMilestones: 2.1.\n\n## First (2.1)\n",
			"docs/p0-x.md":    "# P0-1: accounts\n\n[events](phase-1.md#tests-11)\n",
			"docs/notes.md":   "# Notes\n",
		}
	}
	exists := func(fs files) func(string) bool {
		return func(p string) bool { _, ok := fs[p]; return ok || p == "run.sh" }
	}
	all := func(fs files) []string {
		return append(statusProblems(fs, exists(fs)), linkProblems(fs, exists(fs))...)
	}
	if p := all(good()); len(p) > 0 {
		t.Fatalf("problems in a correct table: %q", p)
	}
	for name, c := range map[string]struct{ file, old, new, want string }{
		"part without a row":        {"docs/p0-x.md", "P0-1", "P0-2", "no row for P0-2"},
		"milestone without a row":   {"docs/phase-2.md", "## First", "## Second (2.2)\n## First", "no row for 2.2"},
		"row twice":                 {"README.md", "[P0-1]", "[1]", "1 has two rows"},
		"unknown status":            {"README.md", "Partly", "Almost", `status "Almost"`},
		"done with an open point":   {"README.md", "Events | Done | –", "Events | Done | Tests", "1 is Done, but"},
		"partly without a reason":   {"README.md", "A test with people", "–", "does not say what is open"},
		"no check":                  {"README.md", "`run.sh`", "–", "does not say what checks it"},
		"unknown make target":       {"README.md", "Events | Done | – | `make test-unit`", "Events | Done | – | `make nothing`", "Makefile does not have"},
		"unknown script":            {"README.md", "run.sh", "gone.sh", "`gone.sh`, which does not exist"},
		"missing cell":              {"README.md", "| Accounts ", "", "4 cells"},
		"no table":                  {"README.md", "Still open", "Open", "0 tables"},
		"status in a document":      {"docs/phase-2.md", "Milestones: 2.1.", "Status: 2.1 done, 2.2 follows.", "a status of its own"},
		"done in a document":        {"docs/phase-2.md", "Milestones: 2.1.", "**2.1 and 2.2 are done**", "a status of its own"},
		"complete in a document":    {"docs/phase-2.md", "Milestones: 2.1.", "See. **Phase 2 is complete**.", "a status of its own"},
		"document nobody links":     {"README.md", "[notes](docs/notes.md)", "", "docs/notes.md: neither"},
		"link to a missing file":    {"docs/p0-x.md", "phase-1.md#", "phase-9.md#", "does not exist"},
		"link to a missing heading": {"docs/p0-x.md", "#tests-11", "#tests-12", "no heading for"},
	} {
		t.Run(name, func(t *testing.T) {
			fs := good()
			if !strings.Contains(fs[c.file], c.old) {
				t.Fatalf("%q is not in %s", c.old, c.file)
			}
			fs[c.file] = strings.Replace(fs[c.file], c.old, c.new, 1)
			if p := all(fs); !strings.Contains(strings.Join(p, "\n"), c.want) {
				t.Errorf("got %q, want %q", p, c.want)
			}
		})
	}
}
