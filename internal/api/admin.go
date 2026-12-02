package api

import (
	_ "embed"
	"net/http"
)

//go:embed web/admin.html
var adminPage []byte

// handleAdminPage 处理 GET /admin 与 /admin/。
//
// 页面本身不要求认证，只返回编译期嵌入的静态 HTML；页面内的 API 调用仍须
// 携带 token。响应禁用缓存、MIME 嗅探、框架嵌入与外部资源加载。
func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "+
			"img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(adminPage)
}
