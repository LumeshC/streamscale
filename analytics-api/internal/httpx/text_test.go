package httpx

import (
	"net/http/httptest"
	"testing"
)

func TestCleanText(t *testing.T) {
	for _, c := range []struct {
		in   string
		max  int
		want string
	}{
		{"abc", 3, "abc"}, {"abcd", 3, "abc"}, {"a\x00b", 10, "a\uFFFDb"}, {"a\xffb", 10, "a\uFFFDb"},
		{"aé", 2, "a"}, {"日本", 3, "日"}, {"日", 2, ""}, {"", 0, ""},
	} {
		if got := CleanText(c.in, c.max); got != c.want || !ValidText(got) {
			t.Errorf("CleanText(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestParseQueryRejectsUnstorableText(t *testing.T) {
	for _, q := range []string{"q=a%00b", "q=%ff%fe"} {
		if err := ParseQuery(httptest.NewRequest("GET", "/x?"+q, nil), "q").Err(); err == nil {
			t.Errorf("%s accepted", q)
		}
	}
	if err := ParseQuery(httptest.NewRequest("GET", "/x?q=caf%C3%A9", nil), "q").Err(); err != nil {
		t.Fatal(err)
	}
}
