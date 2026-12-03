package server

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// swaggerFS 是从原版 admAgent.exe 抓取的 Swagger 文档与 UI 静态资源
// （scripts/parity/capture-swagger-ui.ps1 用隔离实例逐字节落盘，禁用遥测）：
//
//	swagger/doc.json  <- GET /v1/docs/doc.json（OpenAPI 2.0，basePath /v1）
//	swagger-ui/*      <- GET /v1/docs/ 与其 index.html 引用的 css / js / png，另含 oauth2-redirect.html
//
// 不引入 swaggo：原版把 UI 资源 go:embed 在依赖里（internal/swagger + http-swagger），
// 这里用抓取结果原样内嵌，既不新增依赖，又能与原版响应逐字节一致（差分场景 docs_* 守门）。
// adm-binaries 换包后重跑抓取脚本刷新这两个目录。
//
//go:embed swagger/doc.json swagger-ui
var swaggerFS embed.FS

// swaggerContentTypes 与原版实测响应头一致。.js 原版是 application/javascript，
// 不能交给 mime.TypeByExtension（Windows 上读注册表，结果不稳定）。
var swaggerContentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "application/javascript",
	".json": "application/json; charset=utf-8",
	".png":  "image/png",
}

// serveSwagger 提供 /v1/docs/ 下的文档与 UI（对应原版 internal/swagger）。
// 原版行为（2026-11-26 隔离实例实测）：/v1/docs/ 与 /v1/docs/index.html 返回同一份 UI 页面；
// /v1/docs/doc.json 返回文档；未知路径走 404 page not found（text/plain）。
func (s *Server) serveSwagger(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/v1/docs/")
	if name == "" || name == "index.html" {
		name = "index.html"
	}
	// 只提供单层文件名；子目录与 .. 一律按未找到处理
	if !fs.ValidPath(name) || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	embedded := "swagger-ui/" + name
	if name == "doc.json" {
		embedded = "swagger/doc.json"
	}
	data, err := swaggerFS.ReadFile(embedded)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := swaggerContentTypes[path.Ext(name)]
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	if name == "index.html" {
		// 原版模板在这两处保留行尾空格；源文件保持无尾随空白，响应时注入。
		data = bytes.ReplaceAll(data, []byte("window.onload = function() {\n\n"), []byte("window.onload = function() {\n  \n"))
		data = bytes.ReplaceAll(data, []byte("defaultModelsExpandDepth:  1\n"), []byte("defaultModelsExpandDepth:  1 \n"))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
