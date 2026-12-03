package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"vfast/internal/tokenstore"
)

type tokenCreateRequest struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// handleTokenList 处理 GET /api/v1/tokens。
//
// 权限：admin Bearer。返回所有签发令牌的元数据，包括已吊销记录；
// 明文和哈希都不会出现在列表里。
func (s *Server) handleTokenList(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		respondError(w, CodeInternal)
		return
	}
	items, err := s.tokens.List(r.Context())
	if err != nil {
		s.log.Warn("list tokens failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]any{"items": items})
}

// handleTokenCreate 处理 POST /api/v1/tokens。
//
// 权限：admin Bearer。服务端生成 256 位随机令牌，只持久化 SHA-256 哈希；
// 响应中的明文仅返回这一次。
func (s *Server) handleTokenCreate(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		respondError(w, CodeInternal)
		return
	}
	if contentType := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(contentType), "application/json") {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	var value tokenCreateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&value)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("extra JSON value")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	issued, err := s.tokens.Create(r.Context(), value.Name, value.Role)
	switch {
	case errors.Is(err, tokenstore.ErrInvalidName):
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
	case errors.Is(err, tokenstore.ErrInvalidRole):
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
	case err != nil:
		s.log.Warn("create token failed", "error", err)
		respondError(w, CodeInternal)
	default:
		respondOK(w, issued)
	}
}

// handleTokenSecret 处理 GET /api/v1/tokens/{id}/secret。
//
// 权限：admin Bearer。列表只返回掩码，复制时再按需读取完整值。
func (s *Server) handleTokenSecret(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		respondError(w, CodeInternal)
		return
	}
	secret, err := s.tokens.Secret(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, tokenstore.ErrNotFound):
		respondError(w, CodeNotFound)
	case errors.Is(err, tokenstore.ErrRevoked):
		respondCode(w, CodeConflict, map[string]string{"error": "已撤销的令牌不能复制。"})
	case errors.Is(err, tokenstore.ErrSecretUnavailable):
		respondCode(w, CodeConflict, map[string]string{"error": "该令牌是旧版本签发的，只保存了哈希，请重新签发。"})
	case err != nil:
		s.log.Warn("read token secret failed", "error", err)
		respondError(w, CodeInternal)
	default:
		respondOK(w, map[string]string{"token": secret})
	}
}

// handleTokenRevoke 处理 DELETE /api/v1/tokens/{id}。
//
// 权限：admin Bearer。吊销后内存认证表立即更新，重复吊销幂等。
func (s *Server) handleTokenRevoke(w http.ResponseWriter, r *http.Request) {
	if s.tokens == nil {
		respondError(w, CodeInternal)
		return
	}
	item, err := s.tokens.Revoke(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, tokenstore.ErrNotFound):
		respondError(w, CodeNotFound)
	case err != nil:
		s.log.Warn("revoke token failed", "error", err)
		respondError(w, CodeInternal)
	default:
		respondOK(w, map[string]any{"item": item})
	}
}
