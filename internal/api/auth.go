package api

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"vfast/internal/tokenstore"
)

type accessLevel int

const (
	// accessNone 表示未提供或无法识别的凭据。
	accessNone accessLevel = iota
	// accessRead 允许只读接口。
	accessRead
	// accessAdmin 允许扫描等管理员接口。
	accessAdmin
)

type authOutcome int

const (
	// authOK 表示凭据有效。
	authOK authOutcome = iota
	// authMissing 表示没有提供凭据。
	authMissing
	// authInvalid 表示凭据存在但不匹配任何 token。
	authInvalid
)

// credentialLevel 支持 Bearer 头与 api_key 查询参数（便于播放器/ffmpeg 取流）。
func (s *Server) credentialLevel(r *http.Request) (accessLevel, authOutcome) {
	token := ""
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	if token == "" {
		token = r.URL.Query().Get("api_key")
	}
	if token == "" {
		return accessNone, authMissing
	}
	if secureEqual(token, s.cfg.Tokens.Admin) {
		return accessAdmin, authOK
	}
	if secureEqual(token, s.cfg.Tokens.Read) {
		return accessRead, authOK
	}
	if s.tokens != nil {
		if role, ok := s.tokens.Authenticate(token); ok {
			switch role {
			case tokenstore.RoleAdmin:
				return accessAdmin, authOK
			case tokenstore.RoleRead:
				return accessRead, authOK
			}
		}
	}
	return accessNone, authInvalid
}

// secureEqual 对长度相同的非空 token 使用常量时间比较。
func secureEqual(a, b string) bool {
	if a == "" || b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) requireAdminBearer(handler http.HandlerFunc) http.HandlerFunc {
	check := s.require(accessAdmin, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		token, present := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !present || strings.TrimSpace(token) == "" {
			respondError(w, CodeUnauthorized)
			return
		}
		check(w, r)
	}
}

// require 包装一个需要指定权限的处理器。
func (s *Server) require(level accessLevel, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actual, outcome := s.credentialLevel(r)
		switch outcome {
		case authMissing:
			respondError(w, CodeUnauthorized)
			return
		case authInvalid:
			respondError(w, CodeInvalidToken)
			return
		}
		if actual < level {
			respondError(w, CodeForbidden)
			return
		}
		handler(w, r)
	}
}
