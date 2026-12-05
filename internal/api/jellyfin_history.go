package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

const historyPageSize = 250
const historyPersonLimit = 10000

type historySource struct {
	base   *url.URL
	key    string
	client *http.Client
}

type historySourceUser struct {
	ID               string
	Name             string
	LastLoginDate    string
	LastActivityDate string
	Policy           struct{ IsDisabled bool }
}

type historySourceItem struct {
	ID          string
	Type        string
	Name        string
	Path        string
	ProviderIDs map[string]string
	UserData    *jellyfinUserData
}

type historySourcePerson struct {
	ID       string
	Name     string
	UserData *jellyfinUserData
}

type historySyncResult struct {
	userstore.HistoryChanges
	Users           int `json:"users"`
	Matched         int `json:"matched"`
	Unmatched       int `json:"unmatched"`
	Ambiguous       int `json:"ambiguous"`
	PeopleMatched   int `json:"people_matched"`
	PeopleUnmatched int `json:"people_unmatched"`
	PeopleAmbiguous int `json:"people_ambiguous"`
}

func parseHistorySelection(raw json.RawMessage) (userstore.HistorySelection, error) {
	if raw == nil {
		return userstore.HistoryAll, nil
	}
	var fields []string
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) == 0 {
		return 0, errors.New("请至少选择一项同步内容。")
	}
	options := map[string]userstore.HistorySelection{
		"user_profiles": userstore.HistoryProfile, "played": userstore.HistoryPlayed,
		"playback_progress": userstore.HistoryProgress, "play_count": userstore.HistoryPlayCount,
		"last_played": userstore.HistoryLastPlayed, "favorites": userstore.HistoryFavorite,
	}
	var selection userstore.HistorySelection
	for _, field := range fields {
		option := options[field]
		if option == 0 {
			return 0, errors.New("包含未知的同步内容。")
		}
		selection |= option
	}
	return selection, nil
}

func (s *Server) handleJellyfinHistorySync(w http.ResponseWriter, r *http.Request) {
	var input struct {
		URL    string          `json:"url"`
		APIKey string          `json:"api_key"`
		Fields json.RawMessage `json:"fields"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		respondError(w, CodeBodyTooLarge)
		return
	}
	if err != nil || json.Unmarshal(body, &input) != nil {
		respondError(w, CodeInvalidBody)
		return
	}
	selection, err := parseHistorySelection(input.Fields)
	if err != nil {
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
		return
	}
	source, err := newHistorySource(input.URL, input.APIKey)
	if err != nil {
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
		return
	}
	if !s.historySyncMu.TryLock() {
		respondCode(w, CodeConflict, map[string]string{"error": "已有同步正在进行。"})
		return
	}
	defer s.historySyncMu.Unlock()
	ix := s.currentIndex()
	if s.users == nil {
		respondCode(w, CodeConflict, map[string]string{"error": "请确认用户数据库可用。"})
		return
	}
	var matcher historyMatcher
	var peopleMatcher historyPersonMatcher
	if selection.IncludesItems() {
		if ix == nil || ix.Stats().Items == 0 {
			respondCode(w, CodeConflict, map[string]string{"error": "请先扫描媒体库，并确认用户数据库可用。"})
			return
		}
		matcher = newHistoryMatcherFromIndex(ix)
		if selection&userstore.HistoryFavorite != 0 {
			peopleMatcher = newHistoryPersonMatcherFromIndex(ix)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	imports, result, err := source.read(ctx, matcher, peopleMatcher, selection)
	if err != nil {
		respondCode(w, CodeJellyfinSource, map[string]string{"error": err.Error()})
		return
	}
	if selection.IncludesItems() && ix != s.currentIndex() {
		respondCode(w, CodeConflict, map[string]string{"error": "同步期间媒体索引已更新，请重试。"})
		return
	}
	result.HistoryChanges, err = s.users.ImportHistory(ctx, imports, selection)
	if err != nil {
		s.log.Warn("import Jellyfin history failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, result)
}

func newHistorySource(rawURL, key string) (*historySource, error) {
	base, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, errors.New("请输入 HTTP 或 HTTPS 的 Jellyfin 服务地址，可包含反向代理路径。")
	}
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return nil, errors.New("请输入有效的 Jellyfin API Key。")
	}
	return &historySource{base: base, key: key, client: &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (source *historySource) get(ctx context.Context, endpoint string, query url.Values, dst any) error {
	target := source.base.JoinPath(endpoint)
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return errors.New("无法构造 Jellyfin 请求。")
	}
	req.Header.Set("X-Emby-Token", source.key)
	req.Header.Set("Accept", "application/json")
	resp, err := source.client.Do(req)
	if err != nil {
		return errors.New("无法连接 Jellyfin，请检查地址、网络和 TLS。")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Jellyfin %s 返回 HTTP %d，请检查服务地址和 API Key 权限。", endpoint, resp.StatusCode)
	}
	const maxResponse = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse || json.Unmarshal(body, dst) != nil {
		return fmt.Errorf("Jellyfin %s 返回了无效或过大的数据。", endpoint)
	}
	return nil
}

func (source *historySource) read(ctx context.Context, matcher historyMatcher, peopleMatcher historyPersonMatcher, selection userstore.HistorySelection) ([]userstore.HistoryImport, historySyncResult, error) {
	var server struct{ ID string }
	var result historySyncResult
	if err := source.get(ctx, "System/Info", nil, &server); err != nil {
		return nil, result, err
	}
	if strings.TrimSpace(server.ID) == "" {
		return nil, result, errors.New("Jellyfin 未返回有效的服务器 ID。")
	}
	var users []historySourceUser
	if err := source.get(ctx, "Users", url.Values{"IsDisabled": {"false"}}, &users); err != nil {
		return nil, result, err
	}
	if users == nil {
		return nil, result, errors.New("Jellyfin 未返回有效的用户列表。")
	}
	var imports []userstore.HistoryImport
	seenUsers := make(map[string]bool, len(users))
	for _, user := range users {
		if user.Policy.IsDisabled {
			continue
		}
		sourceID := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(user.ID), "-", ""))
		if decoded, err := hex.DecodeString(sourceID); err != nil || len(decoded) != 16 ||
			strings.TrimSpace(user.Name) == "" || seenUsers[sourceID] {
			return nil, result, errors.New("Jellyfin 用户列表包含无效或重复的用户。")
		}
		seenUsers[sourceID] = true
		sum := sha256.Sum256([]byte("jellyfin-history:" + strings.ToLower(strings.TrimSpace(server.ID)) + ":" + sourceID))
		entry := userstore.HistoryImport{
			User: userstore.HistoryUser{ID: hex.EncodeToString(sum[:16]), Name: user.Name,
				LastLoginDate: user.LastLoginDate, LastActivityDate: user.LastActivityDate},
		}
		if selection.IncludesItems() {
			items, err := source.items(ctx, sourceID)
			if err != nil {
				return nil, result, err
			}
			entry.Items = matcher.records(items, &result, selection)
		}
		if selection&userstore.HistoryFavorite != 0 {
			people, err := source.favoritePeople(ctx, sourceID)
			if err != nil {
				return nil, result, err
			}
			entry.Items = append(entry.Items, peopleMatcher.records(people, &result, selection)...)
		}
		imports = append(imports, entry)
		result.Users++
	}
	return imports, result, nil
}

func (source *historySource) items(ctx context.Context, userID string) ([]historySourceItem, error) {
	query := url.Values{
		"UserId": {userID}, "Recursive": {"true"}, "IncludeItemTypes": {"Movie,Episode"},
		"EnableUserData": {"true"}, "EnableImages": {"false"}, "EnableTotalRecordCount": {"true"},
		"Fields": {"Path,ProviderIds"}, "SortBy": {"SortName,DateCreated"}, "Limit": {strconv.Itoa(historyPageSize)},
	}
	var items []historySourceItem
	seen := make(map[string]bool)
	for {
		query.Set("StartIndex", strconv.Itoa(len(items)))
		var page struct {
			Items            []historySourceItem
			TotalRecordCount *int
		}
		if err := source.get(ctx, "Items", query, &page); err != nil {
			return nil, err
		}
		if page.Items == nil || page.TotalRecordCount == nil || *page.TotalRecordCount < len(items)+len(page.Items) {
			return nil, errors.New("Jellyfin 返回了无效的媒体条目分页，请重试。")
		}
		for _, item := range page.Items {
			if item.ID == "" || seen[item.ID] {
				return nil, errors.New("Jellyfin 媒体条目分页出现重复或缺少 ID，请重试。")
			}
			seen[item.ID] = true
		}
		items = append(items, page.Items...)
		if len(items) == *page.TotalRecordCount {
			return items, nil
		}
		if len(page.Items) == 0 {
			return nil, errors.New("Jellyfin 媒体条目分页提前结束，请重试。")
		}
	}
}

func (source *historySource) favoritePeople(ctx context.Context, userID string) ([]historySourcePerson, error) {
	query := url.Values{
		"UserId": {userID}, "IsFavorite": {"true"}, "EnableUserData": {"true"},
		"EnableImages": {"false"}, "Limit": {strconv.Itoa(historyPersonLimit)},
	}
	var page struct {
		Items            []historySourcePerson
		TotalRecordCount *int
	}
	if err := source.get(ctx, "Persons", query, &page); err != nil {
		return nil, err
	}
	// Jellyfin 10.11 的 /Persons 忽略 StartIndex，分页只能靠足够大的 Limit 一次读取。
	if page.Items == nil || page.TotalRecordCount == nil || *page.TotalRecordCount != len(page.Items) {
		return nil, errors.New("Jellyfin 返回了无效或截断的人物收藏列表，请重试。")
	}
	seen := make(map[string]bool, len(page.Items))
	for _, person := range page.Items {
		if person.ID == "" || seen[person.ID] {
			return nil, errors.New("Jellyfin 人物收藏出现重复或缺少 ID，请重试。")
		}
		seen[person.ID] = true
	}
	return page.Items, nil
}

type historyMatcher map[string][]string

type historyPersonMatcher map[string][]string

func newHistoryMatcher(items []model.Item) historyMatcher {
	matcher := make(historyMatcher)
	for _, item := range items {
		matcher.add(item)
	}
	return matcher
}

func newHistoryMatcherFromIndex(ix *index.Index) historyMatcher {
	matcher := make(historyMatcher)
	if ix == nil {
		return matcher
	}
	ix.ForEachMatch(index.Query{Types: []string{model.TypeMovie, model.TypeEpisode}}, func(item *model.Item) bool {
		matcher.add(*item)
		return true
	})
	return matcher
}

func newHistoryPersonMatcherFromIndex(ix *index.Index) historyPersonMatcher {
	matcher := make(historyPersonMatcher)
	if ix == nil {
		return matcher
	}
	ix.ForEachPerson(func(person *model.Person) bool {
		if key := normalizeHistoryPersonName(person.Name); key != "" {
			matcher[key] = append(matcher[key], person.ID)
		}
		return true
	})
	return matcher
}

func normalizeHistoryPersonName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func (matcher historyMatcher) add(item model.Item) {
	if item.Type != model.TypeMovie && item.Type != model.TypeEpisode {
		return
	}
	added := make(map[string]bool)
	add := func(keys []string) {
		for _, key := range keys {
			if !added[key] {
				matcher[key] = append(matcher[key], item.ID)
				added[key] = true
			}
		}
	}
	add(historyKeys(item.Type, item.Path, item.RootPath, item.Name, item.ProviderIDs))
	for _, source := range item.Sources {
		add(historyKeys(item.Type, source.Path, item.RootPath, item.Name, nil))
	}
}

func historyKeys(kind, mediaPath, rootPath, name string, providers map[string]string) []string {
	var keys []string
	if mediaPath != "" {
		clean := path.Clean(strings.ReplaceAll(mediaPath, `\`, "/"))
		keys = append(keys, "path:"+clean)
		if key := historyRootRelativeKey(clean, rootPath); key != "" {
			keys = append(keys, key)
		}
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			keys = append(keys, "file:"+strings.ToLower(path.Base(clean))+"\x00"+name)
		}
	}
	for provider, id := range providers {
		if id = strings.ToLower(strings.TrimSpace(id)); id != "" {
			keys = append(keys, "provider:"+kind+"\x00"+strings.ToLower(strings.TrimSpace(provider))+"\x00"+id)
		}
	}
	return keys
}

// historyRootRelativeKey 把同一媒体库下的远端根目录和本地根目录归一化。
// Jellyfin 的路径通常以库根名开头（如 /japan），本地路径则带挂载前缀
// （如 /media/japan）；去掉各自根名后，相对路径可以稳定地消歧同码重复条目。
func historyRootRelativeKey(mediaPath, rootPath string) string {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(mediaPath), `\`, "/"))
	if clean == "" || clean == "." || clean == "/" {
		return ""
	}
	var rootName, relative string
	if root := strings.TrimSpace(rootPath); root != "" {
		root = path.Clean(strings.ReplaceAll(root, `\`, "/"))
		if root == "." || root == "/" {
			return ""
		}
		prefix := strings.TrimSuffix(root, "/") + "/"
		if !strings.HasPrefix(clean, prefix) {
			return ""
		}
		rootName = path.Base(root)
		relative = strings.TrimPrefix(clean, prefix)
	} else {
		parts := strings.SplitN(strings.TrimPrefix(clean, "/"), "/", 2)
		if len(parts) != 2 {
			return ""
		}
		rootName, relative = parts[0], parts[1]
	}
	if rootName == "" || relative == "" || relative == "." {
		return ""
	}
	return "rootrel:" + strings.ToLower(rootName) + "/" + strings.ToLower(relative)
}

func (matcher historyMatcher) match(item historySourceItem) (string, bool) {
	var groups [4][]string
	for _, key := range historyKeys(item.Type, item.Path, "", item.Name, item.ProviderIDs) {
		switch {
		case strings.HasPrefix(key, "path:"):
			groups[0] = append(groups[0], key)
		case strings.HasPrefix(key, "rootrel:"):
			groups[1] = append(groups[1], key)
		case strings.HasPrefix(key, "file:"):
			groups[2] = append(groups[2], key)
		default:
			groups[3] = append(groups[3], key)
		}
	}
	ambiguous := false
	for _, keys := range groups {
		candidates := make(map[string]bool)
		for _, key := range keys {
			matches := matcher[key]
			if len(matches) > 1 {
				ambiguous = true
			}
			for _, id := range matches {
				candidates[id] = true
			}
		}
		if len(candidates) == 1 {
			for id := range candidates {
				return id, false
			}
		}
		if len(candidates) > 1 {
			ambiguous = true
		}
	}
	return "", ambiguous
}

func (matcher historyMatcher) records(items []historySourceItem, result *historySyncResult, selection userstore.HistorySelection) []model.UserData {
	type match struct {
		id        string
		ambiguous bool
	}
	matches := make([]match, len(items))
	matchedCounts := make(map[string]int)
	for position, item := range items {
		id, ambiguous := matcher.match(item)
		matches[position] = match{id, ambiguous}
		matchedCounts[id]++
	}
	var records []model.UserData
	for position, item := range items {
		if item.UserData == nil {
			continue
		}
		match := matches[position]
		data := item.UserData
		value := model.UserData{ItemID: match.id, PlaybackPositionTicks: max(0, data.PlaybackPositionTicks),
			PlayCount: max(0, data.PlayCount), Played: data.Played, IsFavorite: data.IsFavorite}
		if data.LastPlayedDate != nil {
			value.LastPlayedDate = *data.LastPlayedDate
		}
		hasHistory := selection.HasItemData(value)
		switch {
		case match.ambiguous || (match.id != "" && matchedCounts[match.id] > 1):
			if hasHistory {
				result.Ambiguous++
			}
		case match.id == "":
			if hasHistory {
				result.Unmatched++
			}
		default:
			records = append(records, value)
			if hasHistory {
				result.Matched++
			}
		}
	}
	return records
}

func (matcher historyPersonMatcher) records(people []historySourcePerson, result *historySyncResult, selection userstore.HistorySelection) []model.UserData {
	var records []model.UserData
	for _, person := range people {
		if person.UserData == nil {
			continue
		}
		value := model.UserData{IsFavorite: person.UserData.IsFavorite}
		if !selection.HasItemData(value) {
			continue
		}
		ids := matcher[normalizeHistoryPersonName(person.Name)]
		switch len(ids) {
		case 0:
			result.PeopleUnmatched++
		case 1:
			value.ItemID = ids[0]
			records = append(records, value)
			result.PeopleMatched++
		default:
			result.PeopleAmbiguous++
		}
	}
	return records
}
