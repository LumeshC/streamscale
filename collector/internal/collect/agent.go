package collect

import "strings"

// automated are parts of browser strings that no person's browser sends.
var automated = []string{
	"bot", "crawl", "spider", "slurp", "headless", "lighthouse", "pagespeed", "inspectiontool", "externalhit",
	"preview", "monitor", "uptime", "pingdom", "phantomjs", "curl/", "wget/", "python", "go-http-client", "java/",
	"okhttp", "axios", "node-fetch", "libwww", "httpclient", "scrapy",
}

// agent reads the kind of device and the browser family from a browser string, which is not kept.
// ok is false for known bots and for requests without one.
func agent(ua string) (device, browser string, ok bool) {
	low := strings.ReplaceAll(strings.ToLower(ua), "cubot", "") // a phone brand, not a bot
	if strings.TrimSpace(low) == "" {
		return "", "", false
	}
	for _, a := range automated {
		if strings.Contains(low, a) {
			return "", "", false
		}
	}
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(low, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("ipad", "tablet") || has("android") && !has("mobile"):
		device = "tablet"
	case has("mobi", "iphone"):
		device = "mobile"
	default:
		device = "desktop"
	}
	// Most browsers also name the ones they descend from, so the order matters.
	switch {
	case has("edg/", "edga/", "edgios/"):
		browser = "Edge"
	case has("opr/", "opera"):
		browser = "Opera"
	case has("samsungbrowser/"):
		browser = "Samsung Internet"
	case has("firefox/", "fxios/"):
		browser = "Firefox"
	case has("chrome/", "crios/", "chromium/"):
		browser = "Chrome"
	case has("safari/"):
		browser = "Safari"
	default:
		browser = "Other"
	}
	return device, browser, true
}
