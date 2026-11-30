package extraction

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// trackingParams are dropped from canonical URLs (as are all utm_* parameters).
// Must match TRACKING_PARAMS in extraction-worker/src/streamscale_extraction/normalize.py.
var trackingParams = map[string]bool{
	"fbclid": true, "gclid": true, "dclid": true, "msclkid": true, "mc_cid": true, "mc_eid": true,
	"_ga": true, "igshid": true, "ref_src": true, "yclid": true, "_hsenc": true, "_hsmi": true,
}

// CanonicalURL turns a policy-normalized URL into the identity of a document: tracking
// parameters removed, remaining parameters sorted, fragment dropped. The submitted URL
// is still the one fetched.
func CanonicalURL(normalized string) string {
	u, err := url.Parse(normalized)
	if err != nil {
		return normalized
	}
	u.Fragment, u.RawFragment = "", ""
	type param struct{ key, raw string } // decoded key, original "k=v" text
	var kept []param
	for _, part := range strings.Split(u.RawQuery, "&") {
		if part == "" {
			continue
		}
		k, _, _ := strings.Cut(part, "=")
		dk, err := url.QueryUnescape(k)
		if err != nil {
			dk = k
		}
		lk := strings.ToLower(dk)
		if strings.HasPrefix(lk, "utm_") || trackingParams[lk] {
			continue
		}
		kept = append(kept, param{dk, part})
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].key != kept[j].key {
			return kept[i].key < kept[j].key
		}
		return kept[i].raw < kept[j].raw
	})
	parts := make([]string, len(kept))
	for i, p := range kept {
		parts[i] = p.raw
	}
	u.RawQuery = strings.Join(parts, "&")
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}

// DocumentKey identifies one document of one owner: the same canonical URL extracted with
// the same profile, render mode, OCR option and configuration version.
func DocumentKey(owner, canonical, profile, render string, ocr bool, configVersion string) string {
	b, _ := json.Marshal([]any{owner, canonical, profile, render, ocr, configVersion})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
