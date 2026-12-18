package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

const nativeLookupMaxEntries = 200

var nativeLookupFields = []string{"paths", "provider_ids", "codes", "library", "path_prefix"}

type nativeLookupRequest struct {
	Paths       []string
	ProviderIDs []map[string]string
	Codes       []string
	Library     string
	PathPrefix  string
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
	_, libSet, libCode := s.parseValidatedLibraries(input.Library)
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	cleanPrefix := ""
	if strings.TrimSpace(input.PathPrefix) != "" {
		cleanPrefix = index.CleanLookupPath(input.PathPrefix)
	}
	matches := make([]nativeLookupMatch, 0)
	missing := make([]nativeLookupMissing, 0)
	appendMatches := func(queryType string, query any, found []model.Item) {
		scoped := found
		if libSet != nil || cleanPrefix != "" {
			scoped = make([]model.Item, 0, len(found))
			for _, item := range found {
				if libSet != nil {
					if _, ok := libSet[item.LibraryID]; !ok {
						continue
					}
				}
				if cleanPrefix != "" && !hasLookupPathPrefix(index.CleanLookupPath(item.Path), cleanPrefix) {
					continue
				}
				scoped = append(scoped, item)
			}
		}
		if len(scoped) == 0 {
			missing = append(missing, nativeLookupMissing{QueryType: queryType, Query: query})
			return
		}
		for _, item := range scoped {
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
	if value, exists := raw["library"]; exists && !nativeRawIsNull(value) {
		if err := json.Unmarshal(value, &input.Library); err != nil {
			return input, CodeInvalidParam
		}
	}
	if value, exists := raw["path_prefix"]; exists && !nativeRawIsNull(value) {
		if err := json.Unmarshal(value, &input.PathPrefix); err != nil {
			return input, CodeInvalidParam
		}
	}
	if len(input.Library) > 1024 || len(input.PathPrefix) > 1024 {
		return input, CodeOutOfRange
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

func hasLookupPathPrefix(cleanPath, cleanPrefix string) bool {
	if cleanPrefix == "" || cleanPath == "" {
		return false
	}
	if cleanPrefix == "/" {
		return strings.HasPrefix(cleanPath, "/")
	}
	if cleanPath == cleanPrefix {
		return true
	}
	return strings.HasPrefix(cleanPath, cleanPrefix+"/")
}
