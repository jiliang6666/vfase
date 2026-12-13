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
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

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
	ID            string
	Name          string
	OriginalTitle string
	Overview      string
	PremiereDate  string
	Tags          []string
	ProviderIDs   map[string]string
	ImageTags     map[string]string
	UserData      *jellyfinUserData
}

type historySyncResult struct {
	userstore.HistoryChanges
	Users                 int `json:"users"`
	Matched               int `json:"matched"`
	Unmatched             int `json:"unmatched"`
	Ambiguous             int `json:"ambiguous"`
	PeopleMatched         int `json:"people_matched"`
	PeopleUnmatched       int `json:"people_unmatched"`
	PeopleAmbiguous       int `json:"people_ambiguous"`
	PeopleProfilesUpdated int `json:"people_profiles_updated"`
	PeopleAvatarsSynced   int `json:"people_avatars_synced"`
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
		"people_profiles": userstore.HistoryPeopleProfiles,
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
	needsIndex := selection.IncludesItems() || selection&userstore.HistoryPeopleProfiles != 0
	if needsIndex {
		if ix == nil || ix.Stats().Items == 0 {
			respondCode(w, CodeConflict, map[string]string{"error": "请先扫描媒体库，并确认用户数据库可用。"})
			return
		}
		if selection.IncludesItems() {
			matcher = newHistoryMatcherFromIndex(ix)
		}
		if selection&(userstore.HistoryFavorite|userstore.HistoryPeopleProfiles) != 0 {
			peopleMatcher = newHistoryPersonMatcherFromIndex(ix)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	var imports []userstore.HistoryImport
	var result historySyncResult
	if selection.IncludesItems() || selection&userstore.HistoryProfile != 0 {
		imports, result, err = source.read(ctx, matcher, peopleMatcher, selection)
		if err != nil {
			respondCode(w, CodeJellyfinSource, map[string]string{"error": err.Error()})
			return
		}
	}
	if needsIndex && ix != s.currentIndex() {
		respondCode(w, CodeConflict, map[string]string{"error": "同步期间媒体索引已更新，请重试。"})
		return
	}
	if len(imports) > 0 {
		result.HistoryChanges, err = s.users.ImportHistory(ctx, imports, selection)
		if err != nil {
			s.log.Warn("import Jellyfin history failed", "error", err)
			respondError(w, CodeInternal)
			return
		}
	}
	if selection&userstore.HistoryPeopleProfiles != 0 {
		if err := s.syncJellyfinPeopleProfiles(ctx, source, ix, peopleMatcher, &result); err != nil {
			respondCode(w, CodeJellyfinSource, map[string]string{"error": err.Error()})
			return
		}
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
		"CollapseBoxSetItems": {"false"},
		"EnableUserData":      {"true"}, "EnableImages": {"false"}, "EnableTotalRecordCount": {"true"},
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

func (source *historySource) allPeople(ctx context.Context) ([]historySourcePerson, error) {
	query := url.Values{
		"EnableImages": {"true"}, "EnableUserData": {"false"},
		"Fields": {"Overview,PremiereDate,OriginalTitle,Tags,ProviderIds"},
		"Limit":  {strconv.Itoa(historyPersonLimit)},
	}
	var page struct {
		Items            []historySourcePerson
		TotalRecordCount *int
	}
	if err := source.get(ctx, "Persons", query, &page); err != nil {
		return nil, err
	}
	if page.Items == nil || (page.TotalRecordCount != nil && *page.TotalRecordCount < len(page.Items)) {
		return nil, errors.New("Jellyfin 返回了无效的人物列表，请重试。")
	}
	return page.Items, nil
}

func (source *historySource) personPrimaryImage(ctx context.Context, personID string) ([]byte, string, error) {
	target := source.base.JoinPath("Items", personID, "Images", "Primary")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", errors.New("无法构造 Jellyfin 头像请求。")
	}
	req.Header.Set("X-Emby-Token", source.key)
	resp, err := source.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	const maxImage = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxImage+1))
	if err != nil || len(body) == 0 || len(body) > maxImage {
		return nil, "", errors.New("invalid image payload")
	}
	ext := personImageExt(resp.Header.Get("Content-Type"), body)
	if ext == "" {
		return nil, "", errors.New("unsupported image type")
	}
	return body, ext, nil
}

func personImageExt(contentType string, body []byte) string {
	candidates := []string{strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))}
	if len(body) > 0 {
		candidates = append(candidates, strings.ToLower(http.DetectContentType(body)))
	}
	for _, ct := range candidates {
		switch ct {
		case "image/jpeg", "image/jpg":
			return ".jpg"
		case "image/png":
			return ".png"
		case "image/webp":
			return ".webp"
		case "image/gif":
			return ".gif"
		}
	}
	return ""
}

func normalizeJellyfinBirthDate(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 10 {
		if _, err := time.Parse("2006-01-02", trimmed[:10]); err == nil {
			return trimmed[:10]
		}
	}
	return trimmed
}

func mergePersonProfileFromJellyfin(local *model.Person, remote historySourcePerson) bool {
	changed := false
	if strings.TrimSpace(local.Overview) == "" && strings.TrimSpace(remote.Overview) != "" {
		local.Overview = strings.TrimSpace(remote.Overview)
		changed = true
	}
	if strings.TrimSpace(local.BirthDate) == "" {
		if birth := normalizeJellyfinBirthDate(remote.PremiereDate); birth != "" {
			local.BirthDate = birth
			changed = true
		}
	}
	if strings.TrimSpace(local.OriginalName) == "" && strings.TrimSpace(remote.OriginalTitle) != "" {
		local.OriginalName = strings.TrimSpace(remote.OriginalTitle)
		changed = true
	}
	if len(remote.Tags) > 0 {
		existing := make(map[string]bool, len(local.Tags))
		for _, tag := range local.Tags {
			existing[strings.ToLower(strings.TrimSpace(tag))] = true
		}
		for _, tag := range remote.Tags {
			trimmed := strings.TrimSpace(tag)
			key := strings.ToLower(trimmed)
			if trimmed == "" || existing[key] {
				continue
			}
			local.Tags = append(local.Tags, trimmed)
			existing[key] = true
			changed = true
		}
	}
	if len(remote.ProviderIDs) > 0 {
		if local.ProviderIDs == nil {
			local.ProviderIDs = make(map[string]string, len(remote.ProviderIDs))
		}
		existing := make(map[string]bool, len(local.ProviderIDs))
		for k := range local.ProviderIDs {
			existing[strings.ToLower(strings.TrimSpace(k))] = true
		}
		for k, v := range remote.ProviderIDs {
			key := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			if key == "" || val == "" || existing[strings.ToLower(key)] {
				continue
			}
			local.ProviderIDs[key] = val
			existing[strings.ToLower(key)] = true
			changed = true
		}
	}
	return changed
}

func writePersonAvatarAtomic(dir, personID, ext string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, personID+ext)
	tmp, err := os.CreateTemp(dir, ".avatar-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return dest, nil
}

func (s *Server) syncJellyfinPeopleProfiles(ctx context.Context, source *historySource, ix *index.Index, peopleMatcher historyPersonMatcher, result *historySyncResult) error {
	if s.scanner == nil || ix == nil {
		return nil
	}
	remotePeople, err := source.allPeople(ctx)
	if err != nil {
		return err
	}
	avatarDir := filepath.Join(s.cfg.DataDir, "people")
	for _, remote := range remotePeople {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ids := peopleMatcher[normalizeHistoryPersonName(remote.Name)]
		if len(ids) != 1 {
			continue
		}
		local, ok := ix.Person(ids[0])
		if !ok {
			continue
		}
		profileChanged := mergePersonProfileFromJellyfin(&local, remote)
		avatarChanged := false
		hasLocalAvatar := false
		if local.ImagePath != "" {
			if _, statErr := os.Stat(local.ImagePath); statErr == nil {
				hasLocalAvatar = true
			}
		}
		if !hasLocalAvatar && remote.ID != "" && remote.ImageTags["Primary"] != "" && s.cfg.DataDir != "" {
			data, ext, imgErr := source.personPrimaryImage(ctx, remote.ID)
			if imgErr != nil {
				s.log.Warn("sync Jellyfin person avatar failed", "person", local.Name, "error", imgErr)
			} else if saved, saveErr := writePersonAvatarAtomic(avatarDir, local.ID, ext, data); saveErr != nil {
				s.log.Warn("save Jellyfin person avatar failed", "person", local.Name, "error", saveErr)
			} else {
				local.ImagePath = saved
				avatarChanged = true
			}
		}
		if !profileChanged && !avatarChanged {
			continue
		}
		local.UpdatedAt = time.Now().Unix()
		if err := s.scanner.UpdatePerson(ctx, local); err != nil {
			s.log.Warn("persist synced Jellyfin person failed", "person", local.Name, "error", err)
			continue
		}
		s.applyItemMutation(index.Mutation{Person: &local})
		if profileChanged {
			result.PeopleProfilesUpdated++
		}
		if avatarChanged {
			result.PeopleAvatarsSynced++
		}
	}
	return nil
}

type historyMatcher struct {
	keys        map[string][]string
	multiSource map[string]bool
}

type historyPersonMatcher map[string][]string

func newHistoryMatcher(items []model.Item) historyMatcher {
	matcher := historyMatcher{
		keys:        make(map[string][]string),
		multiSource: make(map[string]bool),
	}
	for _, item := range items {
		matcher.add(item)
	}
	return matcher
}

func newHistoryMatcherFromIndex(ix *index.Index) historyMatcher {
	matcher := historyMatcher{
		keys:        make(map[string][]string),
		multiSource: make(map[string]bool),
	}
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
	return strings.ToLower(strings.Join(strings.Fields(norm.NFC.String(name)), " "))
}

func (matcher historyMatcher) add(item model.Item) {
	if item.Type != model.TypeMovie && item.Type != model.TypeEpisode {
		return
	}
	if len(item.Sources) > 1 {
		matcher.multiSource[item.ID] = true
	}
	added := make(map[string]bool)
	add := func(keys []string) {
		for _, key := range keys {
			if !added[key] {
				matcher.keys[key] = append(matcher.keys[key], item.ID)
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
		clean := path.Clean(strings.ReplaceAll(norm.NFC.String(mediaPath), `\`, "/"))
		keys = append(keys, "path:"+clean)
		if rootPath != "" {
			if key := historyRootRelativeKey(clean, rootPath); key != "" {
				keys = append(keys, key)
			}
		} else {
			keys = append(keys, historyRemoteRootRelativeKeys(clean)...)
		}
		if name = strings.ToLower(strings.TrimSpace(norm.NFC.String(name))); name != "" {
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

// historyRootRelativeKey 把同一媒体库下的本地根目录归一化为 <库根名>/<相对路径>。
func historyRootRelativeKey(mediaPath, rootPath string) string {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(norm.NFC.String(mediaPath)), `\`, "/"))
	if clean == "" || clean == "." || clean == "/" {
		return ""
	}
	root := strings.TrimSpace(norm.NFC.String(rootPath))
	if root == "" {
		return ""
	}
	root = path.Clean(strings.ReplaceAll(root, `\`, "/"))
	if root == "." || root == "/" {
		return ""
	}
	prefix := strings.TrimSuffix(root, "/") + "/"
	if !strings.HasPrefix(clean, prefix) {
		return ""
	}
	rootName := path.Base(root)
	relative := strings.TrimPrefix(clean, prefix)
	if rootName == "" || relative == "" || relative == "." {
		return ""
	}
	return "rootrel:" + strings.ToLower(rootName) + "/" + strings.ToLower(relative)
}

// historyRemoteRootRelativeKeys 为远端 Jellyfin 路径生成从长到短的后缀候选，
// 兼容任意层级的挂载前缀（如 /japan/...、/media/japan/...、/vol1/1000/japan/...）。
func historyRemoteRootRelativeKeys(mediaPath string) []string {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(norm.NFC.String(mediaPath)), `\`, "/"))
	trimmed := strings.TrimPrefix(clean, "/")
	if trimmed == "" || trimmed == "." {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 {
		return nil
	}
	keys := make([]string, 0, len(parts)-1)
	for start := 0; start < len(parts)-1; start++ {
		if parts[start] == "" {
			continue
		}
		keys = append(keys, "rootrel:"+strings.ToLower(strings.Join(parts[start:], "/")))
	}
	return keys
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
	for groupIndex, keys := range groups {
		// rootrel 候选按从长到短（最具体到较短）逐级匹配，命中唯一候选即停止。
		if groupIndex == 1 {
			for _, key := range keys {
				matches := matcher.keys[key]
				if len(matches) == 1 {
					return matches[0], false
				}
				if len(matches) > 1 {
					ambiguous = true
					break
				}
			}
			continue
		}
		candidates := make(map[string]bool)
		for _, key := range keys {
			matches := matcher.keys[key]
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

func mergeMultiVersionUserData(dst *model.UserData, src model.UserData) {
	dst.PlayCount += src.PlayCount
	dst.Played = dst.Played || src.Played
	dst.IsFavorite = dst.IsFavorite || src.IsFavorite
	if src.PlaybackPositionTicks > dst.PlaybackPositionTicks {
		dst.PlaybackPositionTicks = src.PlaybackPositionTicks
	}
	if src.LastPlayedDate != "" {
		if dst.LastPlayedDate == "" {
			dst.LastPlayedDate = src.LastPlayedDate
		} else {
			srcTime, srcErr := time.Parse(time.RFC3339Nano, src.LastPlayedDate)
			dstTime, dstErr := time.Parse(time.RFC3339Nano, dst.LastPlayedDate)
			if srcErr == nil && (dstErr != nil || srcTime.After(dstTime)) {
				dst.LastPlayedDate = src.LastPlayedDate
			}
		}
	}
}

func (matcher historyMatcher) records(items []historySourceItem, result *historySyncResult, selection userstore.HistorySelection) []model.UserData {
	type resolved struct {
		id         string
		ambiguous  bool
		value      model.UserData
		hasData    bool
		hasHistory bool
	}
	entries := make([]resolved, len(items))
	matchedHistoryCounts := make(map[string]int)
	for position, item := range items {
		id, ambiguous := matcher.match(item)
		entry := resolved{id: id, ambiguous: ambiguous}
		if item.UserData != nil {
			data := item.UserData
			value := model.UserData{
				ItemID: id, PlaybackPositionTicks: max(0, data.PlaybackPositionTicks),
				PlayCount: max(0, data.PlayCount), Played: data.Played, IsFavorite: data.IsFavorite,
			}
			if data.LastPlayedDate != nil {
				value.LastPlayedDate = *data.LastPlayedDate
			}
			entry.value = value
			entry.hasData = true
			entry.hasHistory = selection.HasItemData(value)
			if !ambiguous && id != "" && entry.hasHistory {
				matchedHistoryCounts[id]++
			}
		}
		entries[position] = entry
	}
	var records []model.UserData
	mergedIndex := make(map[string]int)
	for _, entry := range entries {
		if !entry.hasData {
			continue
		}
		isMulti := matcher.multiSource[entry.id]
		switch {
		case entry.ambiguous || (entry.id != "" && !isMulti && matchedHistoryCounts[entry.id] > 1):
			if entry.hasHistory {
				result.Ambiguous++
			}
		case entry.id == "":
			if entry.hasHistory {
				result.Unmatched++
			}
		default:
			if !entry.hasHistory {
				if matchedHistoryCounts[entry.id] == 0 {
					if _, exists := mergedIndex[entry.id]; !exists {
						mergedIndex[entry.id] = len(records)
						records = append(records, entry.value)
					}
				}
				continue
			}
			if idx, exists := mergedIndex[entry.id]; exists {
				mergeMultiVersionUserData(&records[idx], entry.value)
			} else {
				mergedIndex[entry.id] = len(records)
				records = append(records, entry.value)
			}
			result.Matched++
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
