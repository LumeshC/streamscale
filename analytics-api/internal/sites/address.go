// Package sites holds the websites users add and the reports about them (Phase 13). A report reads
// a website page by page: each batch of pages is an ordinary extraction job, so address checks,
// robots.txt, per-website limits, retries and crash recovery are those of the extraction pipeline.
package sites

import (
	"net/url"
	"path"
	"strings"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

// Kinds of addresses in a report.
const (
	kindPage    = "page"
	kindFile    = "file" // linked, but not a page (by its extension, or by what came back)
	kindSitemap = "sitemap"
	kindProbe   = "probe"   // asks whether http:// leads to https://
	kindBrowser = "browser" // opens a page that was read in a browser and measures it (Phase 15.1)
)

// fileExt are extensions that are never pages. Such links are listed, not read.
var fileExt = map[string]bool{
	".7z": true, ".apk": true, ".atom": true, ".avi": true, ".avif": true, ".bmp": true, ".bz2": true, ".css": true,
	".csv": true, ".dmg": true, ".doc": true, ".docx": true, ".eot": true, ".epub": true, ".exe": true, ".gif": true,
	".gz": true, ".ico": true, ".ics": true, ".iso": true, ".jpeg": true, ".jpg": true, ".js": true, ".json": true,
	".m4a": true, ".m4v": true, ".mjs": true, ".mov": true, ".mp3": true, ".mp4": true, ".mpg": true, ".msi": true,
	".ods": true, ".odt": true, ".ogg": true, ".otf": true, ".pdf": true, ".pkg": true, ".png": true, ".ppt": true,
	".pptx": true, ".rar": true, ".rss": true, ".rtf": true, ".svg": true, ".tar": true, ".tgz": true, ".tif": true,
	".tiff": true, ".ttf": true, ".txt": true, ".vcf": true, ".wav": true, ".webm": true, ".webp": true, ".wmv": true,
	".woff": true, ".woff2": true, ".xls": true, ".xlsx": true, ".xml": true, ".zip": true,
}

// address is one URL of a website, in the form that identifies it within a report.
type address struct {
	URL  string // what is fetched: normalized, without fragment and tracking parameters
	Host string // without "www."; with the port if it is not the scheme's own
	Key  string // host, path and sorted parameters: http/https and www/non-www are the same page
	Path string // Key without parameters
	Kind string // kindPage or kindFile
}

// hasQuery reports whether the address has parameters.
func (a address) hasQuery() bool { return a.Key != a.Path }

// parseAddress validates raw like a submitted URL and returns its address. The rules for allowed
// destinations are the policy's; the egress proxy checks them again on every connection.
func parseAddress(policy netguard.Policy, raw string) (address, error) {
	norm, err := policy.NormalizeURL(raw)
	if err != nil {
		return address{}, err
	}
	canon := extraction.CanonicalURL(norm)
	u, err := url.Parse(canon)
	if err != nil {
		return address{}, err
	}
	a := address{URL: canon, Host: strings.TrimPrefix(strings.ToLower(u.Host), "www."), Kind: kindPage}
	a.Path = a.Host + u.EscapedPath()
	a.Key = a.Path
	if u.RawQuery != "" {
		a.Key += "?" + u.RawQuery
	}
	if fileExt[strings.ToLower(path.Ext(u.Path))] {
		a.Kind = kindFile
	}
	return a, nil
}

// sitemapOf returns the usual place of a website's sitemap: /sitemap.xml next to the start address.
func sitemapOf(policy netguard.Policy, start address) (address, error) {
	u, err := url.Parse(start.URL)
	if err != nil {
		return address{}, err
	}
	a, err := parseAddress(policy, u.Scheme+"://"+u.Host+"/sitemap.xml")
	a.Kind = kindSitemap
	return a, err
}
