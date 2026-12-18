package sites

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEveryCheckHasRepairSteps(t *testing.T) {
	for _, c := range checks {
		if strings.TrimSpace(steps[c.ID]) == "" {
			t.Errorf("no repair steps for %s", c.ID)
		}
	}
	for id := range steps {
		if _, ok := checkByID[id]; !ok {
			t.Errorf("repair steps for unknown check %s", id)
		}
	}
}

func TestFindingsInputSumsUpBySeverityThenCount(t *testing.T) {
	u := func(s string) *string { return &s }
	fs := []Finding{
		{Check: "title_long", URL: u("https://a.test/1")},
		{Check: "description_missing", URL: u("https://a.test/1")},
		{Check: "description_missing", URL: u("https://a.test/2?x=1")},
		{Check: "broken_page", URL: u("https://a.test/gone")},
		{Check: "sitemap_missing"},
		{Check: "description_missing", URL: u("https://a.test/3")},
		{Check: "description_missing", URL: u("https://a.test/4")},
	}
	got := findingsInput(fs)
	var ids []string
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	if strings.Join(ids, " ") != "broken_page description_missing sitemap_missing title_long" {
		t.Fatalf("order: %v", ids)
	}
	d := got[1]
	if d.Count != 4 || strings.Join(d.Examples, " ") != "/1 /2?x=1 /3" || d.How != steps["description_missing"] || d.Severity != sevWarning {
		t.Fatalf("description_missing: %+v", d)
	}
	if got[2].Count != 1 || len(got[2].Examples) != 0 || got[2].Examples == nil {
		t.Fatalf("website-wide finding: %+v", got[2])
	}
}

func TestGuideInputHashFollowsTheBusinessLine(t *testing.T) {
	in := guideInput{Version: guideInputVersion, Kind: guidePlan, Website: guideWebsite{Name: "Bakery", Host: "a.test"}}
	h1, body, err := in.hash()
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(body, &back); err != nil || back["kind"] != "plan" {
		t.Fatalf("%s %v", body, err)
	}
	b := "bakery in Leeds"
	in.Website.Business = &b
	h2, _, _ := in.hash()
	if h1 == h2 {
		t.Fatal("a new business line must give a new plan")
	}
}

func TestFactsKeepOnlyWhatWasMeasured(t *testing.T) {
	lcp, code := int64(3100), "render_timeout"
	s := &Summary{ExternalLinks: 4,
		Speed: []SpeedPage{{URL: "https://a.test/", Phone: &Measurement{LCP: &lcp}, Desktop: &Measurement{ErrorCode: &code}},
			{URL: "https://a.test/x", ErrorCode: &code}},
		Customers: []CustomerItem{{Item: "phone", State: itemFound}, {Item: "hours", State: itemUnknown}, {Item: "email", State: itemNotFound}}}
	f := factsInput(s)
	if len(f.Speed) != 1 || f.Speed[0].Page != "/" || *f.Speed[0].Phone.LCP != 3100 || f.Speed[0].Desktop != nil {
		t.Fatalf("speed: %+v", f.Speed)
	}
	b, _ := json.Marshal(f.Customers)
	if string(b) != `{"found":["phone"],"not_found":["email"],"unknown":["hours"]}` {
		t.Fatalf("customers: %s", b)
	}
}

func TestQuestionAndBusinessAreChecked(t *testing.T) {
	long := strings.Repeat("x", maxBusiness+1)
	for _, b := range []string{long, "two\nlines"} {
		c := SiteChange{Business: &b}
		if c.check() == nil {
			t.Errorf("accepted %q", b)
		}
	}
	ok, empty := "  bakery in Leeds ", ""
	c := SiteChange{Business: &ok}
	if err := c.check(); err != nil || *c.Business != "bakery in Leeds" {
		t.Fatalf("%v %q", err, *c.Business)
	}
	c = SiteChange{Business: &empty}
	if err := c.check(); err != nil {
		t.Fatal(err)
	}
}
