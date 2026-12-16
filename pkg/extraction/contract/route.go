package contract

import (
	"net/url"
	"path"
	"strings"
)

var documentExt = map[string]bool{".pdf": true, ".docx": true, ".xlsx": true, ".zip": true, ".png": true, ".jpg": true,
	".jpeg": true, ".tif": true, ".tiff": true, ".bmp": true, ".gif": true, ".webp": true}

// IsDocument reports whether a source should go to the document workers: OCR was asked for, or the
// URL's path ends in a document or image extension. It is only a hint, taken before anything is
// fetched. Every worker handles every type, so a wrong guess costs placement, not correctness.
func IsDocument(normalizedURL string, o Options) bool {
	if o.OCR {
		return true
	}
	u, err := url.Parse(normalizedURL)
	return err == nil && documentExt[strings.ToLower(path.Ext(u.Path))]
}
