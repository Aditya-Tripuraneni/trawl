package httpapi

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// The page is written as three files and sent as one, so that a visit is a
// single request.
var (
	//go:embed web/index.html
	pageHTML string
	//go:embed web/style.css
	pageCSS string
	//go:embed web/app.js
	pageJS string
)

// page serves the web page.
type page struct {
	body   []byte
	etag   string
	policy string // the Content-Security-Policy that lets the page work
}

func newPage() *page {
	style, script := "\n"+pageCSS, "\n"+pageJS
	body := []byte(strings.NewReplacer(
		`<link rel="stylesheet" href="style.css">`, "<style>"+style+"</style>",
		`<script type="module" src="app.js"></script>`, `<script type="module">`+script+"</script>",
	).Replace(pageHTML))
	sum := sha256.Sum256(body)
	return &page{
		body: body,
		etag: `"` + hex.EncodeToString(sum[:16]) + `"`,
		// Only the page's own script and style run, it can talk only to this
		// server, and the browser refuses to turn strings into HTML.
		policy: strings.Join([]string{
			"default-src 'none'",
			"script-src " + sourceHash(script),
			"style-src " + sourceHash(style),
			"connect-src 'self'",
			"img-src data:",
			"base-uri 'none'",
			"form-action 'none'",
			"frame-ancestors 'none'",
			"require-trusted-types-for 'script'",
			"trusted-types 'none'",
		}, "; "),
	}
}

func sourceHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func (p *page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache") // ask each time, get a 304
	w.Header().Set("ETag", p.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(p.body))
}
