package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// swaggerGet 发 GET 并返回状态码、Content-Type 与原始 body。
func swaggerGet(t *testing.T, hc *http.Client, base, p string) (int, string, []byte) {
	t.Helper()
	resp, err := hc.Get(base + p)
	if err != nil {
		t.Fatalf("GET %s: %v", p, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), b
}

// TestSwaggerIndexServesUI：/v1/docs/ 与 /v1/docs/index.html 返回同一份 Swagger UI 页面，
// 类型头与原版实测一致（text/html; charset=utf-8）。
func TestSwaggerIndexServesUI(t *testing.T) {
	_, _, hc, base, cleanup := newTestServer(t)
	defer cleanup()
	st1, ct1, b1 := swaggerGet(t, hc, base, "/v1/docs/")
	if st1 != http.StatusOK || ct1 != "text/html; charset=utf-8" {
		t.Fatalf("docs index: status=%d type=%q", st1, ct1)
	}
	if !strings.Contains(string(b1), "<title>Swagger UI</title>") {
		t.Fatalf("docs index is not the Swagger UI page: %.80q", b1)
	}
	st2, ct2, b2 := swaggerGet(t, hc, base, "/v1/docs/index.html")
	if st2 != http.StatusOK || ct2 != ct1 || !bytes.Equal(b2, b1) {
		t.Fatalf("index.html differs from /: status=%d type=%q len=%d vs %d", st2, ct2, len(b2), len(b1))
	}
}

// TestSwaggerDocJSON：doc.json 原样返回内嵌的那份 OpenAPI 2.0 文档（不重新序列化）。
func TestSwaggerDocJSON(t *testing.T) {
	_, _, hc, base, cleanup := newTestServer(t)
	defer cleanup()
	st, ct, b := swaggerGet(t, hc, base, "/v1/docs/doc.json")
	if st != http.StatusOK || ct != "application/json; charset=utf-8" {
		t.Fatalf("doc.json: status=%d type=%q", st, ct)
	}
	want, err := swaggerFS.ReadFile("swagger/doc.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, want) {
		t.Fatalf("doc.json not served verbatim: len=%d, embedded len=%d", len(b), len(want))
	}
	var doc struct {
		Swagger  string         `json:"swagger"`
		BasePath string         `json:"basePath"`
		Paths    map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("doc.json is not valid JSON: %v", err)
	}
	if doc.Swagger != "2.0" || doc.BasePath != "/v1" || len(doc.Paths) == 0 {
		t.Fatalf("doc.json swagger=%q basePath=%q paths=%d", doc.Swagger, doc.BasePath, len(doc.Paths))
	}
}

// TestSwaggerStaticAssets：index.html 引用的静态资源与 oauth2-redirect.html 都可取，
// 类型头与原版实测一致（.js 是 application/javascript）。
func TestSwaggerStaticAssets(t *testing.T) {
	_, _, hc, base, cleanup := newTestServer(t)
	defer cleanup()
	want := map[string]string{
		"swagger-ui.css":                  "text/css; charset=utf-8",
		"swagger-ui-bundle.js":            "application/javascript",
		"swagger-ui-standalone-preset.js": "application/javascript",
		"favicon-16x16.png":               "image/png",
		"favicon-32x32.png":               "image/png",
		"oauth2-redirect.html":            "text/html; charset=utf-8",
	}
	for name, ct := range want {
		st, got, b := swaggerGet(t, hc, base, "/v1/docs/"+name)
		if st != http.StatusOK || got != ct || len(b) == 0 {
			t.Errorf("%s: status=%d type=%q (want %q) len=%d", name, st, got, ct, len(b))
		}
	}
}

// TestSwaggerUnknownAndTraversal：未知路径与子目录是标准 404（原版实测：404 page not found）；
// 路径穿越由 ServeMux 清洗后重定向，不会落到 docs 之外的文件。
func TestSwaggerUnknownAndTraversal(t *testing.T) {
	_, _, hc, base, cleanup := newTestServer(t)
	defer cleanup()
	for _, p := range []string{"/v1/docs/does-not-exist.txt", "/v1/docs/sub/index.html"} {
		st, ct, b := swaggerGet(t, hc, base, p)
		if st != http.StatusNotFound || ct != "text/plain; charset=utf-8" || strings.TrimSpace(string(b)) != "404 page not found" {
			t.Errorf("%s: status=%d type=%q body=%.60q", p, st, ct, b)
		}
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(base + "/v1/docs/../doc.json")
	if err != nil {
		t.Fatal(err)
	}
	loc := resp.Header.Get("Location")
	resp.Body.Close()
	// 状态码是标准库实现细节（本机 go1.27 实测 307），只断言契约：
	// 被重定向到不含 .. 的路径，且跟随重定向后拿不到文档。
	if resp.StatusCode != http.StatusMovedPermanently && resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("traversal: status=%d, want a redirect", resp.StatusCode)
	}
	if strings.Contains(loc, "..") || !strings.HasPrefix(loc, "/v1/doc.json") {
		t.Fatalf("traversal: redirected to %q", loc)
	}
	if st, _, b := swaggerGet(t, hc, base, "/v1/docs/../doc.json"); st != http.StatusNotFound {
		t.Fatalf("traversal followed: status=%d body=%.60q", st, b)
	}
}
