// Command audit decides whether a scanner's JSON report fails the build. It applies one policy to
// tools that have no common way to list exceptions (see ../exceptions.yaml).
//
//	audit -tool govulncheck|pip-audit|npm|codeql [-exceptions file] < report.json
//	audit -tool exceptions   # only checks the exceptions file
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxExceptionAge = 90 * 24 * time.Hour

type exception struct {
	ID        string   `yaml:"id"`
	Statement string   `yaml:"statement"`
	ExpiredAt string   `yaml:"expired_at"`
	Paths     []string `yaml:"paths"`
}

// finding is one problem that fails the build unless an exception covers it.
type finding struct {
	ids  []string // the advisory and its aliases, or the CodeQL rule
	path string   // CodeQL only
	text string
}

func loadExceptions(r io.Reader, now time.Time) ([]exception, error) {
	var f struct {
		Vulnerabilities []exception `yaml:"vulnerabilities"`
	}
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("exceptions: %w", err)
	}
	for _, e := range f.Vulnerabilities {
		if e.ID == "" || strings.TrimSpace(e.Statement) == "" {
			return nil, fmt.Errorf("exception %q needs an id and a statement", e.ID)
		}
		until, err := time.Parse(time.DateOnly, e.ExpiredAt)
		if err != nil {
			return nil, fmt.Errorf("exception %s: expired_at must be a date (YYYY-MM-DD): %w", e.ID, err)
		}
		if !until.After(now) {
			return nil, fmt.Errorf("exception %s expired on %s: fix it or review it again", e.ID, e.ExpiredAt)
		}
		if until.Sub(now) > maxExceptionAge {
			return nil, fmt.Errorf("exception %s: expired_at is more than 90 days ahead", e.ID)
		}
	}
	return f.Vulnerabilities, nil
}

func excepted(f finding, list []exception) bool {
	for _, e := range list {
		if !slices.Contains(f.ids, e.ID) {
			continue
		}
		if f.path == "" {
			return true
		}
		for _, p := range e.Paths {
			if ok, _ := path.Match(p, f.path); ok {
				return true
			}
		}
	}
	return false
}

// govulncheck: vulnerable functions that our code reaches, when a fixed version exists.
func govulncheck(r io.Reader) ([]finding, error) {
	aliases := map[string][]string{}
	found := map[string]finding{}
	sawConfig := false
	dec := json.NewDecoder(r)
	for {
		var m struct {
			Config *struct{} `json:"config"`
			OSV    *struct {
				ID      string   `json:"id"`
				Aliases []string `json:"aliases"`
			} `json:"osv"`
			Finding *struct {
				OSV   string `json:"osv"`
				Fixed string `json:"fixed_version"`
				Trace []struct {
					Module   string `json:"module"`
					Version  string `json:"version"`
					Function string `json:"function"`
				} `json:"trace"`
			} `json:"finding"`
		}
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		sawConfig = sawConfig || m.Config != nil
		if m.OSV != nil {
			aliases[m.OSV.ID] = m.OSV.Aliases
		}
		if f := m.Finding; f != nil && f.Fixed != "" && len(f.Trace) > 0 && f.Trace[0].Function != "" {
			t := f.Trace[0]
			found[f.OSV+t.Module] = finding{ids: []string{f.OSV}, text: fmt.Sprintf("%s %s@%s, fixed in %s", f.OSV, t.Module, t.Version, f.Fixed)}
		}
	}
	if !sawConfig {
		return nil, errors.New("not a govulncheck report")
	}
	var out []finding
	for _, f := range found {
		f.ids = append(f.ids, aliases[f.ids[0]]...)
		out = append(out, f)
	}
	return out, nil
}

// pip-audit gives no severity, so every vulnerability with a fixed version counts.
func pipAudit(r io.Reader) ([]finding, error) {
	var rep struct {
		Dependencies []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			Skip    string `json:"skip_reason"`
			Vulns   []struct {
				ID      string   `json:"id"`
				Aliases []string `json:"aliases"`
				Fix     []string `json:"fix_versions"`
			} `json:"vulns"`
		} `json:"dependencies"`
	}
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, err
	}
	if len(rep.Dependencies) == 0 {
		return nil, errors.New("not a pip-audit report, or it lists no packages")
	}
	var out []finding
	for _, d := range rep.Dependencies {
		if d.Skip != "" {
			return nil, fmt.Errorf("%s was not checked: %s", d.Name, d.Skip)
		}
		for _, v := range d.Vulns {
			if len(v.Fix) > 0 {
				out = append(out, finding{ids: append([]string{v.ID}, v.Aliases...),
					text: fmt.Sprintf("%s %s@%s, fixed in %s", v.ID, d.Name, d.Version, strings.Join(v.Fix, ", "))})
			}
		}
	}
	return out, nil
}

// npm: high and critical advisories that have a fix.
func npmAudit(r io.Reader) ([]finding, error) {
	var rep struct {
		Version         int `json:"auditReportVersion"`
		Vulnerabilities map[string]struct {
			Fix json.RawMessage   `json:"fixAvailable"`
			Via []json.RawMessage `json:"via"`
		} `json:"vulnerabilities"`
	}
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, err
	}
	if rep.Version != 2 {
		return nil, errors.New("not an npm audit report")
	}
	var out []finding
	for name, v := range rep.Vulnerabilities {
		if string(v.Fix) == "false" {
			continue
		}
		for _, raw := range v.Via {
			var a struct {
				Title, URL, Severity string
			}
			if json.Unmarshal(raw, &a) != nil { // a string: the advisory is listed under that package
				continue
			}
			if a.Severity == "high" || a.Severity == "critical" {
				id := path.Base(a.URL)
				out = append(out, finding{ids: []string{id}, text: fmt.Sprintf("%s %s (%s): %s", id, name, a.Severity, a.Title)})
			}
		}
	}
	return out, nil
}

type sarifRule struct {
	ID         string `json:"id"`
	Properties struct {
		Severity string `json:"security-severity"`
	} `json:"properties"`
}

// codeql: security results rated high or critical (7.0 and up).
func codeql(r io.Reader) ([]finding, error) {
	var rep struct {
		Runs []struct {
			Tool struct {
				Driver struct {
					Rules []sarifRule `json:"rules"`
				} `json:"driver"`
				Extensions []struct {
					Rules []sarifRule `json:"rules"`
				} `json:"extensions"`
			} `json:"tool"`
			Results []struct {
				RuleID  string `json:"ruleId"`
				Message struct {
					Text string `json:"text"`
				} `json:"message"`
				Locations []struct {
					Physical struct {
						Artifact struct {
							URI string `json:"uri"`
						} `json:"artifactLocation"`
						Region struct {
							Line int `json:"startLine"`
						} `json:"region"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return nil, err
	}
	if len(rep.Runs) == 0 {
		return nil, errors.New("not a SARIF report")
	}
	var out []finding
	for _, run := range rep.Runs {
		rules := run.Tool.Driver.Rules
		for _, e := range run.Tool.Extensions {
			rules = append(rules, e.Rules...)
		}
		severity := map[string]float64{}
		for _, rule := range rules {
			if s, err := strconv.ParseFloat(rule.Properties.Severity, 64); err == nil {
				severity[rule.ID] = s
			}
		}
		for _, res := range run.Results {
			if severity[res.RuleID] < 7 {
				continue
			}
			f := finding{ids: []string{res.RuleID}, path: "unknown"}
			line := 0
			if len(res.Locations) > 0 {
				f.path = res.Locations[0].Physical.Artifact.URI
				line = res.Locations[0].Physical.Region.Line
			}
			f.text = fmt.Sprintf("%s %s:%d: %s", res.RuleID, f.path, line, res.Message.Text)
			out = append(out, f)
		}
	}
	return out, nil
}

func run(tool, exceptionsFile string, in io.Reader, out io.Writer, now time.Time) error {
	ef, err := os.Open(exceptionsFile)
	if err != nil {
		return err
	}
	defer ef.Close()
	list, err := loadExceptions(ef, now)
	if err != nil {
		return err
	}
	parse, ok := map[string]func(io.Reader) ([]finding, error){
		"govulncheck": govulncheck, "pip-audit": pipAudit, "npm": npmAudit, "codeql": codeql,
		"exceptions": func(io.Reader) ([]finding, error) { return nil, nil },
	}[tool]
	if !ok {
		return fmt.Errorf("unknown tool %q", tool)
	}
	all, err := parse(in)
	if err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].text < all[j].text })
	all = slices.CompactFunc(all, func(a, b finding) bool { return a.text == b.text })
	failed := 0
	for _, f := range all {
		if excepted(f, list) {
			fmt.Fprintln(out, "excepted:", f.text)
			continue
		}
		failed++
		fmt.Fprintln(out, "FAIL:", f.text)
	}
	if failed > 0 {
		return fmt.Errorf("%s: %d problem(s) to fix", tool, failed)
	}
	fmt.Fprintf(out, "%s: ok\n", tool)
	return nil
}

func main() {
	tool := flag.String("tool", "", "govulncheck, pip-audit, npm, codeql or exceptions")
	file := flag.String("exceptions", "infrastructure/security/exceptions.yaml", "exceptions file")
	flag.Parse()
	if err := run(*tool, *file, os.Stdin, os.Stdout, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
