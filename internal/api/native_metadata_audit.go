package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

const (
	defaultAuditLimit     = 50
	maxAuditLimit         = 500
	maxTagNormalizeItems  = 500
	tagNormalizeBodyLimit = 256 << 10
)

var derivedTagPrefixes = []string{"发行商：", "系列：", "来源："}

type tagAliasRule struct {
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Source string `json:"source,omitempty"`
	Target string `json:"target,omitempty"`
}

func (r tagAliasRule) pair() (string, string) {
	src := strings.TrimSpace(r.From)
	if src == "" {
		src = strings.TrimSpace(r.Source)
	}
	dst := strings.TrimSpace(r.To)
	if dst == "" {
		dst = strings.TrimSpace(r.Target)
	}
	return src, dst
}

type tagNormalizationRules struct {
	Aliases     []tagAliasRule `json:"aliases,omitempty"`
	BlockedTags []string       `json:"blocked_tags,omitempty"`
}

func (r tagNormalizationRules) isEmpty() bool {
	for _, a := range r.Aliases {
		src, dst := a.pair()
		if src != "" && dst != "" {
			return false
		}
	}
	for _, b := range r.BlockedTags {
		if strings.TrimSpace(b) != "" {
			return false
		}
	}
	return true
}

// normalizeTags 对齐客户端 TagNormalizationRuleSet.normalize：
// 派生前缀标签（发行商：/系列：/来源：）仅整理空白并跳过空值或 None；
// 普通标签按去空白 -> 屏蔽广告词子串剔除 -> 别名替换（首个命中生效）-> 忽略大小写保序去重。
func (r tagNormalizationRules) normalizeTags(tags []string) []string {
	aliasMap := make(map[string]string, len(r.Aliases))
	for _, rule := range r.Aliases {
		src, dst := rule.pair()
		if src == "" || dst == "" {
			continue
		}
		key := strings.ToLower(src)
		if _, exists := aliasMap[key]; !exists {
			aliasMap[key] = dst
		}
	}
	blocked := make([]string, 0, len(r.BlockedTags))
	for _, raw := range r.BlockedTags {
		if trimmed := strings.ToLower(strings.TrimSpace(raw)); trimmed != "" {
			blocked = append(blocked, trimmed)
		}
	}
	isBlocked := func(value string) bool {
		lower := strings.ToLower(value)
		for _, term := range blocked {
			if strings.Contains(lower, term) {
				return true
			}
		}
		return false
	}

	seen := make(map[string]struct{}, len(tags))
	result := make([]string, 0, len(tags))
	for _, raw := range tags {
		item := strings.TrimSpace(raw)
		if item == "" || item == "None" {
			continue
		}
		output := ""
		matchedDerived := false
		for _, prefix := range derivedTagPrefixes {
			if strings.HasPrefix(item, prefix) {
				matchedDerived = true
				suffix := strings.TrimSpace(strings.TrimPrefix(item, prefix))
				if suffix != "" && suffix != "None" {
					output = prefix + suffix
				}
				break
			}
		}
		if !matchedDerived {
			if isBlocked(item) {
				continue
			}
			mapped := item
			if replacement, ok := aliasMap[strings.ToLower(item)]; ok {
				mapped = replacement
			}
			if mapped == "" || isBlocked(mapped) {
				continue
			}
			output = mapped
		}
		if output == "" {
			continue
		}
		dedupeKey := strings.ToLower(output)
		if _, dup := seen[dedupeKey]; !dup {
			seen[dedupeKey] = struct{}{}
			result = append(result, output)
		}
	}
	return result
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func normalizeAuditIssue(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tags", "tag_issues":
		return "tags", true
	default:
		return normalizeIncompleteIssue(raw)
	}
}

type metadataAuditRequest struct {
	Library  string                `json:"library,omitempty"`
	Type     string                `json:"type,omitempty"`
	Issues   []string              `json:"issues,omitempty"`
	TagRules tagNormalizationRules `json:"tag_rules,omitempty"`
	Limit    *int                  `json:"limit,omitempty"`
	Offset   *int                  `json:"offset,omitempty"`
}

type metadataAuditEntry struct {
	Item           itemView `json:"item"`
	Issues         []string `json:"issues"`
	NormalizedTags []string `json:"normalized_tags,omitempty"`
}

type metadataAuditSummary struct {
	AuditedCount   int            `json:"audited_count"`
	MatchedCount   int            `json:"matched_count"`
	MissingByField map[string]int `json:"missing_by_field"`
}

type metadataAuditResponse struct {
	Items   []metadataAuditEntry `json:"items"`
	Total   int                  `json:"total"`
	Offset  int                  `json:"offset"`
	Limit   int                  `json:"limit"`
	Summary metadataAuditSummary `json:"summary"`
}

var metadataAuditFields = []string{"library", "type", "issues", "tag_rules", "limit", "offset"}

// handleMetadataAudit 处理 POST /api/v1/audit/metadata。
//
// 权限：read。合并元数据完整性缺失（overview/image/people/code/year/genre/runtime/studio）
// 与标签归一化规则（aliases + blocked_tags）进行单次服务端体检，避免有标签规则时退化为客户端全库拉取。
func (s *Server) handleMetadataAudit(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	raw, code := nativeReadJSONObject(w, r, tagNormalizeBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, metadataAuditFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	encoded, _ := json.Marshal(raw)
	var req metadataAuditRequest
	if err := json.Unmarshal(encoded, &req); err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	libraries, _, libCode := s.parseValidatedLibraries(req.Library)
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	itemType := strings.TrimSpace(req.Type)
	if !validItemType(itemType) {
		respondError(w, CodeInvalidParam)
		return
	}
	limit := defaultAuditLimit
	if req.Limit != nil {
		if *req.Limit < 1 || *req.Limit > maxAuditLimit {
			respondError(w, CodeOutOfRange)
			return
		}
		limit = *req.Limit
	}
	offset := 0
	if req.Offset != nil {
		if *req.Offset < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		offset = *req.Offset
	}

	issueFilter := make(map[string]struct{}, len(req.Issues))
	includeCode := false
	for _, rawIssue := range req.Issues {
		norm, ok := normalizeAuditIssue(rawIssue)
		if !ok {
			respondError(w, CodeInvalidParam)
			return
		}
		issueFilter[norm] = struct{}{}
		if norm == "code" {
			includeCode = true
		}
	}
	hasTagRules := !req.TagRules.isEmpty()
	if len(issueFilter) == 0 {
		includeCode = true
	}

	type scoredAudit struct {
		item           model.Item
		issues         []string
		normalizedTags []string
	}
	auditedCount := 0
	missingByField := make(map[string]int)
	matched := make([]scoredAudit, 0)

	ix.ForEachMatch(index.Query{
		LibraryIDs: libraries,
		Type:       itemType,
	}, func(item *model.Item) bool {
		auditedCount++
		rawIssues := itemAuditIssues(*item, includeCode)
		var normalizedTags []string
		if hasTagRules && len(item.Tags) > 0 {
			after := req.TagRules.normalizeTags(item.Tags)
			if !stringSliceEqual(item.Tags, after) {
				rawIssues = append(rawIssues, "tags")
				normalizedTags = after
			}
		}
		if len(rawIssues) == 0 {
			return true
		}
		filtered := rawIssues
		if len(issueFilter) > 0 {
			filtered = make([]string, 0, len(rawIssues))
			for _, issue := range rawIssues {
				if _, ok := issueFilter[issue]; ok {
					filtered = append(filtered, issue)
				}
			}
			if len(filtered) == 0 {
				return true
			}
		}
		for _, issue := range filtered {
			missingByField[issue]++
		}
		var outTags []string
		for _, issue := range filtered {
			if issue == "tags" {
				outTags = normalizedTags
				break
			}
		}
		matched = append(matched, scoredAudit{
			item:           *item,
			issues:         filtered,
			normalizedTags: outTags,
		})
		return true
	})

	sort.SliceStable(matched, func(i, j int) bool {
		if len(matched[i].issues) != len(matched[j].issues) {
			return len(matched[i].issues) > len(matched[j].issues)
		}
		li := strings.ToLower(matched[i].item.Name)
		lj := strings.ToLower(matched[j].item.Name)
		if li != lj {
			return li < lj
		}
		return matched[i].item.ID < matched[j].item.ID
	})

	total := len(matched)
	entries := make([]metadataAuditEntry, 0, min(limit, total))
	for _, idx := range paginateEntries(total, offset, limit) {
		entry := matched[idx]
		view := viewItem(entry.item)
		canDelete := s.nativeCanDelete(r, entry.item)
		view.CanDelete = &canDelete
		entries = append(entries, metadataAuditEntry{
			Item:           view,
			Issues:         entry.issues,
			NormalizedTags: entry.normalizedTags,
		})
	}

	respondOK(w, metadataAuditResponse{
		Items:  entries,
		Total:  total,
		Offset: offset,
		Limit:  limit,
		Summary: metadataAuditSummary{
			AuditedCount:   auditedCount,
			MatchedCount:   total,
			MissingByField: missingByField,
		},
	})
}

type tagNormalizeRequest struct {
	Library  string                `json:"library,omitempty"`
	ItemIDs  []string              `json:"item_ids,omitempty"`
	DryRun   bool                  `json:"dry_run,omitempty"`
	TagRules tagNormalizationRules `json:"tag_rules"`
}

type tagNormalizeItemResult struct {
	ItemID string   `json:"item_id"`
	Name   string   `json:"name,omitempty"`
	Status string   `json:"status"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
	Error  string   `json:"error,omitempty"`
}

type tagNormalizeResponse struct {
	DryRun    bool                     `json:"dry_run"`
	Scanned   int                      `json:"scanned"`
	Updated   int                      `json:"updated"`
	Unchanged int                      `json:"unchanged"`
	Failed    int                      `json:"failed"`
	NotFound  int                      `json:"not_found"`
	Results   []tagNormalizeItemResult `json:"results"`
}

var tagNormalizeFields = []string{"library", "item_ids", "dry_run", "tag_rules"}

// handleBatchTagNormalize 处理 POST /api/v1/items/tags/normalize。
//
// 权限：write Bearer。按别名与屏蔽词规则批量预览（dry_run=true）或原子写回 sidecar 与 catalog 并刷新内存索引。
func (s *Server) handleBatchTagNormalize(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	raw, code := nativeReadJSONObject(w, r, tagNormalizeBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, tagNormalizeFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	encoded, _ := json.Marshal(raw)
	var req tagNormalizeRequest
	if err := json.Unmarshal(encoded, &req); err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	if req.TagRules.isEmpty() {
		respondError(w, CodeInvalidParam)
		return
	}
	libraries, libSet, libCode := s.parseValidatedLibraries(req.Library)
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	if len(req.ItemIDs) > maxTagNormalizeItems {
		respondError(w, CodeOutOfRange)
		return
	}
	if !req.DryRun && s.scanner == nil {
		respondError(w, CodeInternal)
		return
	}

	var targets []model.Item
	results := make([]tagNormalizeItemResult, 0)
	notFound := 0

	if len(req.ItemIDs) > 0 {
		seen := make(map[string]struct{}, len(req.ItemIDs))
		for _, rawID := range req.ItemIDs {
			id := strings.TrimSpace(rawID)
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			item, ok := ix.Item(id)
			if !ok {
				notFound++
				results = append(results, tagNormalizeItemResult{ItemID: id, Status: "not_found"})
				continue
			}
			if libSet != nil {
				if _, inLib := libSet[item.LibraryID]; !inLib {
					notFound++
					results = append(results, tagNormalizeItemResult{ItemID: id, Name: item.Name, Status: "not_found"})
					continue
				}
			}
			targets = append(targets, item)
		}
	} else {
		ix.ForEachMatch(index.Query{
			LibraryIDs: libraries,
		}, func(item *model.Item) bool {
			targets = append(targets, *item)
			return true
		})
	}

	updatedCount := 0
	unchangedCount := 0
	failedCount := 0
	now := time.Now().Unix()

	for _, item := range targets {
		if len(item.Tags) == 0 {
			unchangedCount++
			continue
		}
		after := req.TagRules.normalizeTags(item.Tags)
		if stringSliceEqual(item.Tags, after) {
			unchangedCount++
			continue
		}
		if req.DryRun {
			updatedCount++
			results = append(results, tagNormalizeItemResult{
				ItemID: item.ID,
				Name:   item.Name,
				Status: "would_update",
				Before: append([]string(nil), item.Tags...),
				After:  after,
			})
			continue
		}
		updated := item
		updated.Tags = after
		updated.UpdatedAt = now
		stored, err := s.scanner.WriteItemMetadataWithRevision(r.Context(), updated, sidecarMetadata(updated))
		if err != nil {
			failedCount++
			results = append(results, tagNormalizeItemResult{
				ItemID: item.ID,
				Name:   item.Name,
				Status: "failed",
				Before: append([]string(nil), item.Tags...),
				After:  after,
				Error:  err.Error(),
			})
			continue
		}
		s.applyItemMutation(index.Mutation{Upsert: &stored})
		updatedCount++
		results = append(results, tagNormalizeItemResult{
			ItemID: item.ID,
			Name:   stored.Name,
			Status: "updated",
			Before: append([]string(nil), item.Tags...),
			After:  append([]string(nil), stored.Tags...),
		})
	}

	respondOK(w, tagNormalizeResponse{
		DryRun:    req.DryRun,
		Scanned:   len(targets),
		Updated:   updatedCount,
		Unchanged: unchangedCount,
		Failed:    failedCount,
		NotFound:  notFound,
		Results:   results,
	})
}
