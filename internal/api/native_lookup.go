package api

import (
	"encoding/json"
	"net/http"

	"vfast/internal/index"
	"vfast/internal/model"
)

const nativeLookupMaxEntries = 200

var nativeLookupFields = []string{"paths", "provider_ids", "codes"}

type nativeLookupRequest struct {
	Paths       []string
	ProviderIDs []map[string]string
	Codes       []string
}

type nativeLookupMatch struct {
	QueryType string   `json:"query_type"`
	Query     any      `json:"query"`
	Item      itemView `json:"item"`
}

type nativeLookupMissing struct {
	QueryType string `json:"query_type"`
	Query     any    `json:"query"`
}

// handleNativeItemLookup 按路径、provider ID 或外部编码批量定位条目。
// 查询映射已在 index.Build 阶段预建，每次请求直接 O(1) 命中。
func (s *Server) handleNativeItemLookup(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	raw, code := nativeReadJSONObject(w, r, nativeLookupBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, nativeLookupFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	input, code := nativeParseLookupRequest(raw)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	matches := make([]nativeLookupMatch, 0)
	missing := make([]nativeLookupMissing, 0)
	appendMatches := func(queryType string, query any, found []model.Item) {
		if len(found) == 0 {
			missing = append(missing, nativeLookupMissing{QueryType: queryType, Query: query})
			return
		}
		for _, item := range found {
			matches = append(matches, nativeLookupMatch{
				QueryType: queryType, Query: query, Item: viewItem(item),
			})
		}
	}
	for _, query := range input.Paths {
		appendMatches("path", query, ix.LookupPath(query))
	}
	for _, query := range input.ProviderIDs {
		appendMatches("provider_ids", query, ix.LookupProviderIDs(query))
	}
	for _, query := range input.Codes {
		appendMatches("codes", query, ix.LookupCode(query))
	}
	respondOK(w, map[string]any{"items": matches, "missing": missing})
}

func nativeCleanPath(raw string) string {
	return index.CleanLookupPath(raw)
}

func nativeParseLookupRequest(raw map[string]json.RawMessage) (nativeLookupRequest, int) {
	var input nativeLookupRequest
	if value, exists := raw["paths"]; exists && !nativeRawIsNull(value) {
		if err := json.Unmarshal(value, &input.Paths); err != nil {
			return input, CodeInvalidParam
		}
	}
	if value, exists := raw["provider_ids"]; exists && !nativeRawIsNull(value) {
		if err := json.Unmarshal(value, &input.ProviderIDs); err != nil {
			return input, CodeInvalidParam
		}
	}
	if value, exists := raw["codes"]; exists && !nativeRawIsNull(value) {
		if err := json.Unmarshal(value, &input.Codes); err != nil {
			return input, CodeInvalidParam
		}
	}
	total := len(input.Paths) + len(input.ProviderIDs) + len(input.Codes)
	if total == 0 {
		return input, CodeInvalidParam
	}
	if total > nativeLookupMaxEntries {
		return input, CodeOutOfRange
	}
	for _, value := range input.Paths {
		if len(value) > 1024 {
			return input, CodeOutOfRange
		}
	}
	for _, value := range input.Codes {
		if len(value) > 1024 {
			return input, CodeOutOfRange
		}
	}
	for _, values := range input.ProviderIDs {
		for key, value := range values {
			if len(key) > 1024 || len(value) > 1024 {
				return input, CodeOutOfRange
			}
		}
	}
	return input, CodeOK
}
