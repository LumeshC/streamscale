package extraction

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

func parse(t *testing.T, body string) (*Submission, error) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/extractions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return ParseSubmission(r, netguard.DefaultPolicy(), 100)
}

func TestSubmitAIOptions(t *testing.T) {
	plain, err := parse(t, `{"urls":["https://example.com/"]}`)
	if err != nil || plain.AI != nil {
		t.Fatalf("no ai: %v %+v", err, plain)
	}
	withAI, err := parse(t, `{"urls":["https://example.com/"],"ai":{"features":["summary","entities"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if withAI.AI == nil || len(withAI.AI.Features) != 2 || withAI.AI.Version != 1 {
		t.Fatalf("ai options %+v", withAI.AI)
	}
	if withAI.RequestHash == plain.RequestHash {
		t.Error("AI options must be part of the request hash (same key, different AI = conflict)")
	}

	_, err = parse(t, `{"urls":["https://example.com/"],"ai":{"features":["summary","poetry"]}}`)
	var ae *httpx.APIError
	if !errors.As(err, &ae) || len(ae.Details) != 1 || ae.Details[0].Field != "ai.features[1]" {
		t.Fatalf("bad feature: %v", err)
	}
	_, err = parse(t, `{"urls":["https://example.com/"],"ai":{"features":[]}}`)
	if err == nil {
		t.Fatal("empty feature list accepted")
	}
}

// The hash of a request without "ai" must not change with Phase 9 (it is stored with
// every job and compared on idempotent replays).
func TestRequestHashWithoutAIUnchanged(t *testing.T) {
	s := &Submission{NormalizedURLs: []string{"https://example.com/"}, Profile: "news", RenderMode: "auto",
		Options: contract.Options{OCR: true}}
	// The Phase 8 canonical form, verbatim.
	canon, _ := json.Marshal(struct {
		URLs    []string         `json:"urls"`
		Profile string           `json:"profile"`
		Render  string           `json:"render"`
		Options contract.Options `json:"options"`
	}{s.NormalizedURLs, s.Profile, s.RenderMode, s.Options})
	sum := sha256.Sum256(canon)
	if got, want := requestHash(s), hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("hash changed for requests without ai: %s != %s", got, want)
	}
}
