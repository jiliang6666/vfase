package index

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"math/bits"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"vfast/internal/model"
)

// DuplicateOptions 控制疑似重复条目检测的范围与阈值。
type DuplicateOptions struct {
	LibraryIDs       []string
	Mode             string  // "", "all", "visual", "metadata"
	MinVisualScore   float64 // 默认 0.90
	MaxPhashDistance int     // 默认 8
}

// DuplicateItem 是重复组内的单条媒体摘要。
type DuplicateItem struct {
	Item            model.Item `json:"item"`
	SizeBytes       int64      `json:"size_bytes"`
	Width           int        `json:"width,omitempty"`
	Height          int        `json:"height,omitempty"`
	DurationSeconds int64      `json:"duration_seconds,omitempty"`
	MissingFields   []string   `json:"missing_fields,omitempty"`
	MetadataStatus  string     `json:"metadata_status"`
	RecommendedKeep bool       `json:"recommended_keep"`
}

// DuplicateGroup 是一组疑似重复条目及其推荐保留项。
type DuplicateGroup struct {
	GroupID           string          `json:"group_id"`
	Reason            string          `json:"reason"`
	Confidence        float64         `json:"confidence"`
	MatchCode         string          `json:"match_code,omitempty"`
	PhashDistance     int             `json:"phash_distance,omitempty"`
	VisualScore       float64         `json:"visual_score,omitempty"`
	RecommendedKeepID string          `json:"recommended_keep_id"`
	ReclaimableBytes  int64           `json:"reclaimable_bytes"`
	Items             []DuplicateItem `json:"items"`
}

// SeriesCandidateGroup 是一组共享同一基础番号但分属不同集/章/上下部的系列作品。
type SeriesCandidateGroup struct {
	SeriesCode    string          `json:"series_code"`
	SuggestedName string          `json:"suggested_name,omitempty"`
	ItemCount     int             `json:"item_count"`
	Items         []DuplicateItem `json:"items"`
}

// DuplicateReport 是重复检测的完整结果。
type DuplicateReport struct {
	Groups              []DuplicateGroup       `json:"groups"`
	TotalGroups         int                    `json:"total_groups"`
	TotalDuplicateItems int                    `json:"total_duplicate_items"`
	ReclaimableBytes    int64                  `json:"reclaimable_bytes"`
	SeriesCandidates    []SeriesCandidateGroup `json:"series_candidates,omitempty"`
}

var duplicateCodePattern = regexp.MustCompile(`(?i)\b([a-z]{2,8})[-_]?(\d{2,6})(?:[-_](?:ep|part|pt|cd|disc)?(\d{1,3}))?\b`)
var duplicateFC2Pattern = regexp.MustCompile(`(?i)\bfc2[-_ ]?(?:ppv[-_ ]?)?(\d{5,8})\b`)
var duplicateEPPattern = regexp.MustCompile(`(?i)\b(?:ep|part|pt)[-_ ]?(\d{1,3})\b`)
var duplicateCNChapterPattern = regexp.MustCompile(`(?:第([一二三四五六七八九十\d]+)[章集话期回部]|篇章([一二三四五六七八九十\d]+)|[（(]([上中下])[）)]|([上下])集)`)

type duplicateEdge struct {
	a, b          int
	metaMatch     bool
	visualMatch   bool
	matchCode     string
	phashDistance int
	visualScore   float64
	confidence    float64
}

// FindDuplicates 检测索引中的疑似重复条目，融合元数据番号匹配与零模型视觉特征。
func (ix *Index) FindDuplicates(opts DuplicateOptions) DuplicateReport {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = "all"
	}
	minVisual := opts.MinVisualScore
	if minVisual <= 0 {
		minVisual = 0.90
	}
	maxPhash := opts.MaxPhashDistance
	if maxPhash <= 0 {
		maxPhash = 8
	}

	var libSet map[string]struct{}
	if len(opts.LibraryIDs) > 0 {
		libSet = make(map[string]struct{}, len(opts.LibraryIDs))
		for _, id := range opts.LibraryIDs {
			if id != "" {
				libSet[id] = struct{}{}
			}
		}
	}

	candidates := make([]int, 0, len(ix.items))
	for ordinal := range ix.items {
		if ix.removed.contains(ordinal) {
			continue
		}
		item := ix.items[ordinal]
		if item.IsTVContainer() || item.Path == "" {
			continue
		}
		if libSet != nil {
			if _, ok := libSet[item.LibraryID]; !ok {
				continue
			}
		}
		candidates = append(candidates, ordinal)
	}
	if len(candidates) < 2 {
		return DuplicateReport{Groups: []DuplicateGroup{}, SeriesCandidates: []SeriesCandidateGroup{}}
	}

	// 预提取每条候选的系列基础番号与分集标识，用于：
	// 1) 避免把同一系列的不同分集（如 MD-0190-1 与 MD-0190-2）误判为重复影片；
	// 2) 汇总为 series_candidates，方便用户按系列归类。
	type seriesTag struct {
		base string
		part string
	}
	seriesTags := make(map[int]seriesTag, len(candidates))
	seriesBuckets := make(map[string][]int)
	for _, ordinal := range candidates {
		base, part := extractSeriesTag(ix.items[ordinal])
		if base != "" && part != "" {
			seriesTags[ordinal] = seriesTag{base: base, part: part}
			seriesBuckets[base] = append(seriesBuckets[base], ordinal)
		}
	}
	isDifferentSeriesPart := func(a, b int) bool {
		ta, oka := seriesTags[a]
		tb, okb := seriesTags[b]
		return oka && okb && ta.base == tb.base && ta.part != tb.part
	}

	type pairKey struct{ a, b int }
	edges := make(map[pairKey]*duplicateEdge)
	addEdge := func(a, b int) *duplicateEdge {
		if a > b {
			a, b = b, a
		}
		key := pairKey{a, b}
		edge := edges[key]
		if edge == nil {
			edge = &duplicateEdge{a: a, b: b, phashDistance: 64}
			edges[key] = edge
		}
		return edge
	}

	if mode == "all" || mode == "metadata" {
		byKey := make(map[string][]int)
		for _, ordinal := range candidates {
			for _, key := range duplicateMetadataKeys(ix.items[ordinal]) {
				byKey[key] = append(byKey[key], ordinal)
			}
		}
		for key, group := range byKey {
			if len(group) < 2 {
				continue
			}
			for i := 0; i < len(group); i++ {
				for j := i + 1; j < len(group); j++ {
					if isDifferentSeriesPart(group[i], group[j]) {
						continue
					}
					edge := addEdge(group[i], group[j])
					edge.metaMatch = true
					if edge.matchCode == "" {
						edge.matchCode = key
					}
					if edge.confidence < 0.85 {
						edge.confidence = 0.85
					}
				}
			}
		}
	}

	if mode == "all" || mode == "visual" {
		featured := make([]int, 0, len(candidates))
		for _, ordinal := range candidates {
			if ix.featureSlots[ordinal] >= 0 {
				featured = append(featured, ordinal)
			}
		}
		for i := 0; i < len(featured); i++ {
			leftOrd := featured[i]
			leftSlot := int(ix.featureSlots[leftOrd])
			leftHashes := ix.frameHashes.at(leftSlot)
			for j := i + 1; j < len(featured); j++ {
				rightOrd := featured[j]
				if isDifferentSeriesPart(leftOrd, rightOrd) {
					continue
				}
				rightSlot := int(ix.featureSlots[rightOrd])
				rightHashes := ix.frameHashes.at(rightSlot)
				visual := ix.visualVectors.cosineAt(leftSlot, rightSlot)
				nearDup, dist := minHashDistance(leftHashes, rightHashes)

				matched := false
				if len(leftHashes) > 0 && len(rightHashes) > 0 {
					if nearDup || dist <= maxPhash {
						if visual >= minVisual || dist <= 4 {
							matched = true
						}
					}
				} else if visual >= math.Max(minVisual, 0.96) && similarDuration(ix.items[leftOrd], ix.items[rightOrd]) {
					matched = true
				}
				if !matched {
					continue
				}
				edge := addEdge(leftOrd, rightOrd)
				edge.visualMatch = true
				if dist < edge.phashDistance {
					edge.phashDistance = dist
				}
				if visual > edge.visualScore {
					edge.visualScore = visual
				}
				conf := visualConfidence(dist, maxPhash, visual)
				if edge.metaMatch {
					conf = math.Min(1.0, math.Max(conf, 0.95))
				}
				if conf > edge.confidence {
					edge.confidence = conf
				}
			}
		}
	}

	seriesCandidates := buildSeriesCandidates(ix, seriesBuckets, func(ord int) string {
		return seriesTags[ord].part
	})

	if len(edges) == 0 {
		return DuplicateReport{Groups: []DuplicateGroup{}, SeriesCandidates: seriesCandidates}
	}

	parent := make(map[int]int, len(candidates))
	var find func(int) int
	find = func(x int) int {
		p, ok := parent[x]
		if !ok {
			parent[x] = x
			return x
		}
		if p != x {
			parent[x] = find(p)
		}
		return parent[x]
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}
	for _, edge := range edges {
		union(edge.a, edge.b)
	}

	clusters := make(map[int][]int)
	seenNode := make(map[int]struct{})
	for _, edge := range edges {
		for _, node := range []int{edge.a, edge.b} {
			if _, ok := seenNode[node]; ok {
				continue
			}
			seenNode[node] = struct{}{}
			root := find(node)
			clusters[root] = append(clusters[root], node)
		}
	}

	clusterEdges := make(map[int][]*duplicateEdge, len(clusters))
	for _, edge := range edges {
		root := find(edge.a)
		clusterEdges[root] = append(clusterEdges[root], edge)
	}

	groups := make([]DuplicateGroup, 0, len(clusters))
	var totalReclaimable int64
	totalItems := 0
	for root, ordinals := range clusters {
		if len(ordinals) < 2 {
			continue
		}
		hasMeta, hasVisual := false, false
		bestDist := 64
		bestVisual := 0.0
		bestConf := 0.0
		matchCode := ""
		for _, edge := range clusterEdges[root] {
			if edge.metaMatch {
				hasMeta = true
				if matchCode == "" || (edge.matchCode != "" && edge.matchCode < matchCode) {
					matchCode = edge.matchCode
				}
			}
			if edge.visualMatch {
				hasVisual = true
				if edge.phashDistance < bestDist {
					bestDist = edge.phashDistance
				}
				if edge.visualScore > bestVisual {
					bestVisual = edge.visualScore
				}
			}
			if edge.confidence > bestConf {
				bestConf = edge.confidence
			}
		}
		reason := "visual_similar"
		switch {
		case hasMeta && hasVisual:
			reason = "same_code_and_visual"
		case hasMeta:
			reason = "same_code"
		}

		members := make([]DuplicateItem, 0, len(ordinals))
		ids := make([]string, 0, len(ordinals))
		for _, ordinal := range ordinals {
			item := ix.items[ordinal]
			ids = append(ids, item.ID)
			missing := model.MissingFields(item)
			status := "complete"
			if len(missing) > 0 {
				status = "incomplete"
			}
			w, h := itemVideoResolution(item)
			members = append(members, DuplicateItem{
				Item:            item,
				SizeBytes:       itemTotalSize(item),
				Width:           w,
				Height:          h,
				DurationSeconds: item.RuntimeTicks / 10_000_000,
				MissingFields:   missing,
				MetadataStatus:  status,
			})
		}
		sort.Slice(members, func(i, j int) bool {
			return compareDuplicateKeep(members[i], members[j])
		})
		members[0].RecommendedKeep = true
		keepID := members[0].Item.ID

		var reclaimable int64
		for i := 1; i < len(members); i++ {
			reclaimable += members[i].SizeBytes
		}
		totalReclaimable += reclaimable
		totalItems += len(members)

		slices.Sort(ids)
		sum := sha256.Sum256([]byte(strings.Join(ids, "\x00")))
		group := DuplicateGroup{
			GroupID:           "dup-" + hex.EncodeToString(sum[:8]),
			Reason:            reason,
			Confidence:        round4(bestConf),
			MatchCode:         matchCode,
			RecommendedKeepID: keepID,
			ReclaimableBytes:  reclaimable,
			Items:             members,
		}
		if hasVisual {
			if bestDist < 64 {
				group.PhashDistance = bestDist
			}
			group.VisualScore = round4(bestVisual)
		}
		groups = append(groups, group)
	}

	sort.Slice(groups, func(i, j int) bool {
		if groups[i].ReclaimableBytes != groups[j].ReclaimableBytes {
			return groups[i].ReclaimableBytes > groups[j].ReclaimableBytes
		}
		if groups[i].Confidence != groups[j].Confidence {
			return groups[i].Confidence > groups[j].Confidence
		}
		return groups[i].GroupID < groups[j].GroupID
	})

	return DuplicateReport{
		Groups:              groups,
		TotalGroups:         len(groups),
		TotalDuplicateItems: totalItems,
		ReclaimableBytes:    totalReclaimable,
		SeriesCandidates:    seriesCandidates,
	}
}

func buildSeriesCandidates(ix *Index, buckets map[string][]int, partOf func(int) string) []SeriesCandidateGroup {
	out := make([]SeriesCandidateGroup, 0)
	for base, ordinals := range buckets {
		if len(ordinals) < 2 {
			continue
		}
		distinctParts := make(map[string]struct{}, len(ordinals))
		members := make([]DuplicateItem, 0, len(ordinals))
		allAssignedSeries := true
		for _, ord := range ordinals {
			distinctParts[partOf(ord)] = struct{}{}
			item := ix.items[ord]
			if !itemHasSeries(item) {
				allAssignedSeries = false
			}
			missing := model.MissingFields(item)
			status := "complete"
			if len(missing) > 0 {
				status = "incomplete"
			}
			w, h := itemVideoResolution(item)
			members = append(members, DuplicateItem{
				Item:            item,
				SizeBytes:       itemTotalSize(item),
				Width:           w,
				Height:          h,
				DurationSeconds: item.RuntimeTicks / 10_000_000,
				MissingFields:   missing,
				MetadataStatus:  status,
			})
		}
		if len(distinctParts) < 2 || allAssignedSeries {
			continue
		}
		sort.Slice(members, func(i, j int) bool {
			return members[i].Item.Path < members[j].Item.Path
		})
		out = append(out, SeriesCandidateGroup{
			SeriesCode:    base,
			SuggestedName: base,
			ItemCount:     len(members),
			Items:         members,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ItemCount != out[j].ItemCount {
			return out[i].ItemCount > out[j].ItemCount
		}
		return out[i].SeriesCode < out[j].SeriesCode
	})
	return out
}

func itemHasSeries(item model.Item) bool {
	if strings.TrimSpace(item.Series) != "" {
		return true
	}
	for _, tag := range item.Tags {
		t := strings.TrimSpace(tag)
		if strings.HasPrefix(t, "系列:") || strings.HasPrefix(t, "系列：") {
			return true
		}
	}
	return false
}

func extractSeriesTag(item model.Item) (base string, part string) {
	candidates := []string{
		item.Name,
		item.OriginalTitle,
		strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path)),
	}
	for _, raw := range candidates {
		_, b, p := parseProductCodeWithPart(raw)
		if b != "" {
			base = b
			if p != "" {
				return b, p
			}
			break
		}
	}
	if base == "" {
		return "", ""
	}
	for _, raw := range candidates {
		if p := extractLoosePartToken(raw); p != "" {
			return base, p
		}
	}
	return base, ""
}

func extractLoosePartToken(raw string) string {
	if m := duplicateEPPattern.FindStringSubmatch(raw); len(m) == 2 {
		return strings.TrimLeft(m[1], "0")
	}
	if m := duplicateCNChapterPattern.FindStringSubmatch(raw); len(m) >= 5 {
		for _, g := range m[1:] {
			if g != "" {
				return normalizeCNNumber(g)
			}
		}
	}
	return ""
}

func normalizeCNNumber(s string) string {
	switch s {
	case "一", "上":
		return "1"
	case "二", "中":
		return "2"
	case "三", "下":
		return "3"
	case "四":
		return "4"
	case "五":
		return "5"
	case "六":
		return "6"
	case "七":
		return "7"
	case "八":
		return "8"
	case "九":
		return "9"
	case "十":
		return "10"
	default:
		trimmed := strings.TrimLeft(s, "0")
		if trimmed == "" {
			return "0"
		}
		return trimmed
	}
}

func parseProductCodeWithPart(raw string) (fullCode, baseCode, partToken string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", ""
	}
	if match := duplicateFC2Pattern.FindStringSubmatch(raw); len(match) == 2 {
		code := "FC2-PPV-" + match[1]
		return code, "", ""
	}
	match := duplicateCodePattern.FindStringSubmatch(raw)
	if len(match) != 4 {
		return "", "", ""
	}
	prefix := strings.ToUpper(match[1])
	switch prefix {
	case "HD", "FHD", "UHD", "MP", "MKV", "AVI", "DVD", "CD", "PART", "DISC", "EP", "S0", "H264", "H265", "X264", "X265", "AAC", "DTS":
		return "", "", ""
	}
	num := strings.TrimLeft(match[2], "0")
	if num == "" {
		num = "0"
	}
	for len(num) < 3 {
		num = "0" + num
	}
	base := prefix + "-" + num
	part := strings.TrimLeft(match[3], "0")
	if match[3] != "" && part == "" {
		part = "0"
	}
	if part != "" {
		return base + "-" + part, base, part
	}
	return base, base, ""
}

func duplicateMetadataKeys(item model.Item) []string {
	keys := make([]string, 0, 4)
	seen := make(map[string]struct{}, 4)
	add := func(k string) {
		if k == "" {
			return
		}
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for provider, val := range item.ProviderIDs {
		p := strings.ToLower(strings.TrimSpace(provider))
		v := strings.ToUpper(strings.TrimSpace(val))
		if v == "" {
			continue
		}
		switch p {
		case "avscrape", "imdb", "tmdb":
			add(p + ":" + v)
		}
	}
	candidates := []string{
		item.Name,
		item.OriginalTitle,
		strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path)),
	}
	basePart := ""
	for _, candidate := range candidates {
		if p := extractLoosePartToken(candidate); p != "" {
			basePart = p
			break
		}
	}
	for _, candidate := range candidates {
		full, base, part := parseProductCodeWithPart(candidate)
		if full != "" {
			if part == "" && base != "" && basePart != "" {
				full = base + "-" + basePart
			}
			add("code:" + full)
			break
		}
	}
	if item.Type == model.TypeMovie && item.ProductionYear > 0 {
		norm := normalizeDuplicateTitle(item.Name)
		if len(norm) >= 3 {
			add(norm + "#" + itoa(item.ProductionYear))
		}
	}
	return keys
}

func extractProductCode(raw string) string {
	full, _, _ := parseProductCodeWithPart(raw)
	return full
}

func normalizeDuplicateTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r >= 0x4e00 {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func minHashDistance(left, right []uint64) (bool, int) {
	if len(left) == 0 || len(right) == 0 {
		return false, 64
	}
	nearDup, nearDist := nearDuplicateHashes(left, right)
	best := nearDist
	if best == 0 && !nearDup {
		best = 64
		for _, a := range left {
			for _, b := range right {
				if d := bits.OnesCount64(a ^ b); d < best {
					best = d
				}
			}
		}
	}
	return nearDup, best
}

func similarDuration(a, b model.Item) bool {
	if a.RuntimeTicks <= 0 || b.RuntimeTicks <= 0 {
		return true
	}
	diff := a.RuntimeTicks - b.RuntimeTicks
	if diff < 0 {
		diff = -diff
	}
	larger := max(a.RuntimeTicks, b.RuntimeTicks)
	return float64(diff)/float64(larger) <= 0.05
}

func visualConfidence(dist, maxPhash int, visual float64) float64 {
	hashScore := 0.0
	if dist < 64 && maxPhash > 0 {
		hashScore = clamp01(1.0 - float64(dist)/float64(maxPhash*2))
	}
	vis := clamp01(visual)
	if hashScore > 0 {
		return clamp01(0.55*hashScore + 0.45*vis)
	}
	return vis
}

func itemVideoResolution(item model.Item) (int, int) {
	bestW, bestH := 0, 0
	for _, src := range item.Sources {
		for _, st := range src.Streams {
			if strings.EqualFold(st.Type, "Video") && st.Width*st.Height > bestW*bestH {
				bestW, bestH = st.Width, st.Height
			}
		}
	}
	return bestW, bestH
}

func itemTotalSize(item model.Item) int64 {
	if len(item.Sources) == 0 {
		return item.SizeBytes
	}
	var sum int64
	for _, src := range item.Sources {
		sum += src.Size
	}
	if sum > 0 {
		return sum
	}
	return item.SizeBytes
}

func compareDuplicateKeep(a, b DuplicateItem) bool {
	resA, resB := a.Width*a.Height, b.Width*b.Height
	if resA != resB {
		return resA > resB
	}
	if a.SizeBytes != b.SizeBytes {
		return a.SizeBytes > b.SizeBytes
	}
	if len(a.MissingFields) != len(b.MissingFields) {
		return len(a.MissingFields) < len(b.MissingFields)
	}
	return a.Item.ID < b.Item.ID
}
