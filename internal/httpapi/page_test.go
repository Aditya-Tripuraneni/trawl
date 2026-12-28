package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func servePage(t *testing.T, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header = header
	rec := httptest.NewRecorder()
	newPage().ServeHTTP(rec, req)
	return rec
}

// The policy allows exactly the inline script and style that the page has; a
// hash that does not match would leave users with a dead page.
func TestPagePolicyMatchesItsContent(t *testing.T) {
	rec := servePage(t, nil)
	body := rec.Body.String()
	for tag, directive := range map[string]string{"script": "script-src", "style": "style-src"} {
		blocks := regexp.MustCompile(`(?s)<`+tag+`[^>]*>(.*?)</`+tag+`>`).FindAllStringSubmatch(body, -1)
		if len(blocks) != 1 {
			t.Errorf("%d %s elements, want 1", len(blocks), tag)
			continue
		}
		sum := sha256.Sum256([]byte(blocks[0][1]))
		want := directive + " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		if !strings.Contains(newPage().policy, want) {
			t.Errorf("policy %q does not allow the page's own %s", newPage().policy, tag)
		}
	}
}

func TestPageIsSelfContained(t *testing.T) {
	body := servePage(t, nil).Body.String()
	if !strings.HasPrefix(body, "<!doctype html>") {
		t.Error("no doctype")
	}
	if m := regexp.MustCompile(`(?i)(src|href)="(https?:)?//[^"]*"|@import|url\(\s*['"]?http`).FindString(body); m != "" {
		t.Errorf("loads something from elsewhere: %s", m)
	}
	if m := regexp.MustCompile(`(?i)innerHTML|outerHTML|insertAdjacentHTML|document\.write|\son[a-z]+="|\sstyle="`).FindString(body); m != "" {
		t.Errorf("uses %q, which is unsafe or blocked by the policy", m)
	}
}

func TestPageIsNotSentAgainWhenUnchanged(t *testing.T) {
	first := servePage(t, nil)
	tag := first.Header().Get("ETag")
	if tag == "" || first.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("headers: %v", first.Header())
	}
	second := servePage(t, http.Header{"If-None-Match": {tag}})
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Errorf("got %d with %d bytes, want 304 and none", second.Code, second.Body.Len())
	}
}
