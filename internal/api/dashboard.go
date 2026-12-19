package api

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

const dashboardFavoriteLimit = 200

type dashboardCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type dashboardLibrary struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Items         int    `json:"items"`
	PlayableItems int    `json:"playable_items"`
	Titles        int    `json:"titles"`
	Movies        int    `json:"movies"`
	Series        int    `json:"series"`
	Episodes      int    `json:"episodes"`
}

type overviewData struct {
	PlaybackMetrics     playbackMetricSnapshot `json:"playback_metrics"`
	Items               int                    `json:"items"`
	PlayableItems       int                    `json:"playable_items"`
	Titles              int                    `json:"titles"`
	Movies              int                    `json:"movies"`
	Series              int                    `json:"series"`
	Episodes            int                    `json:"episodes"`
	People              int                    `json:"people"`
	Actors              int                    `json:"actors"`
	Tags                int                    `json:"tags"`
	Studios             int                    `json:"studios"`
	Genres              int                    `json:"genres"`
	Favorites           int                    `json:"favorites"`
	FavoriteActors      []string               `json:"favorite_actors,omitempty"`
	FavoriteActorCount  int                    `json:"favorite_actor_count"`
	FavoriteMovies      []string               `json:"favorite_movies,omitempty"`
	FavoriteMovieCount  int                    `json:"favorite_movie_count"`
	Played              int                    `json:"played"`
	Resume              int                    `json:"resume"`
	Plays               int                    `json:"plays"`
	WatchedMilliseconds int64                  `json:"watched_milliseconds"`
	Sessions            int                    `json:"sessions"`
	Recent7             int                    `json:"recent_7d"`
	Recent30            int                    `json:"recent_30d"`
	WithOverview        int                    `json:"with_overview"`
	WithImages          int                    `json:"with_images"`
	TotalHours          int                    `json:"total_hours"`
	AverageRating       float64                `json:"average_rating"`
	UserID              string                 `json:"user_id"`
	Libraries           []dashboardLibrary     `json:"libraries"`
	Years               []dashboardCount       `json:"years"`
	Decades             []dashboardCount       `json:"decades"`
	TopGenres           []dashboardCount       `json:"top_genres"`
	TopTags             []dashboardCount       `json:"top_tags"`
	TopStudios          []dashboardCount       `json:"top_studios"`
	TopActors           []dashboardCount       `json:"top_actors"`
	Ratings             []dashboardCount       `json:"ratings"`
	Runtimes            []dashboardCount       `json:"runtimes"`
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	markDeprecated(w, "/api/v1/home")
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	stats := ix.Stats()
	content := ix.ContentSummary()
	movies := make([]model.Item, 0, stats.Types[model.TypeMovie])
	ix.ForEachMatch(index.Query{Types: []string{model.TypeMovie}}, func(item *model.Item) bool {
		if item.Type == model.TypeMovie {
			movies = append(movies, *item)
		}
		return true
	})
	actorCounts := make(map[string]int)
	actorNames := make(map[string]string)
	ix.ForEachItem(func(item *model.Item) bool {
		collectItemActors(item, actorCounts, actorNames)
		return true
	})
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(r.URL.Query().Get("UserId"))
	}
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	genreValues := ix.Values("genres")
	tagValues := ix.Values("tags")
	studioValues := ix.Values("studios")
	topActors := buildActorCounts(actorCounts, actorNames)
	out := overviewData{
		PlaybackMetrics: s.playbackMetrics.snapshot(),
		Items:           stats.Items, PlayableItems: content.PlayableItems, Titles: content.Titles,
		Movies: stats.Types[model.TypeMovie], Series: stats.Types[model.TypeSeries],
		Episodes: stats.Types[model.TypeEpisode], People: stats.People,
		Actors: len(actorCounts), Tags: len(tagValues), Studios: len(studioValues), Genres: len(genreValues),
		UserID: userID, Years: movieYearCounts(movies), Decades: decadeCounts(movies),
		TopGenres:  limitCounts(countValues(genreValues), 10),
		TopTags:    limitCounts(countValues(tagValues), 10),
		TopStudios: limitCounts(countValues(studioValues), 10),
		TopActors:  limitCounts(topActors, 10), Ratings: ratingCounts(movies), Runtimes: runtimeCounts(movies),
	}
	now := time.Now().Unix()
	var totalRuntimeTicks int64
	ratedMovies := 0
	for _, item := range movies {
		if item.UpdatedAt >= now-7*86400 {
			out.Recent7++
		}
		if item.UpdatedAt >= now-30*86400 {
			out.Recent30++
		}
		if item.Overview != "" {
			out.WithOverview++
		}
		if len(item.Images) > 0 {
			out.WithImages++
		}
		if item.RuntimeTicks > 0 {
			totalRuntimeTicks += item.RuntimeTicks
		}
		if item.CommunityRating > 0 {
			out.AverageRating += item.CommunityRating
			ratedMovies++
		}
	}
	out.TotalHours = int(totalRuntimeTicks / 36_000_000_000)
	if ratedMovies > 0 {
		out.AverageRating = math.Round(out.AverageRating/float64(ratedMovies)*10) / 10
	}
	if s.users != nil {
		if behavior, err := s.users.Stats(r.Context()); err == nil {
			out.Sessions = behavior.Active
		}
		if favoriteActors, count, err := s.favoriteActorNames(r, userID); err == nil {
			out.FavoriteActors = favoriteActors
			out.FavoriteActorCount = count
		}
		movieIDs := make([]string, 0, len(movies))
		for _, movie := range movies {
			movieIDs = append(movieIDs, movie.ID)
		}
		if userData, err := s.users.UserDataByItemIDs(r.Context(), userID, movieIDs); err == nil {
			var favoriteMovies []string
			for _, movie := range movies {
				data := userData[movie.ID]
				if data.IsFavorite {
					out.Favorites++
					favoriteMovies = append(favoriteMovies, movie.Name)
				}
				if data.Played {
					out.Played++
				}
				if data.PlaybackPositionTicks > 0 && !data.Played {
					out.Resume++
				}
				out.Plays += data.PlayCount
				out.WatchedMilliseconds += data.WatchedMilliseconds
			}
			sort.Strings(favoriteMovies)
			if len(favoriteMovies) > dashboardFavoriteLimit {
				favoriteMovies = favoriteMovies[:dashboardFavoriteLimit]
			}
			out.FavoriteMovies = favoriteMovies
		}
		out.FavoriteMovieCount = out.Favorites
	}
	for _, library := range s.currentLibraries() {
		total, _ := ix.Items(index.Query{LibraryIDs: []string{library.ID}, Limit: 1, WithTotal: true})
		content := ix.ContentSummaryForLibrary(library.ID)
		movies, _ := ix.Items(index.Query{LibraryIDs: []string{library.ID}, Type: model.TypeMovie, Limit: 1, WithTotal: true})
		series, _ := ix.Items(index.Query{LibraryIDs: []string{library.ID}, Type: model.TypeSeries, Limit: 1, WithTotal: true})
		episodes, _ := ix.Items(index.Query{LibraryIDs: []string{library.ID}, Type: model.TypeEpisode, Limit: 1, WithTotal: true})
		out.Libraries = append(out.Libraries, dashboardLibrary{
			ID: library.ID, Name: library.Name, Items: total.Total,
			PlayableItems: content.PlayableItems, Titles: content.Titles,
			Movies: movies.Total, Series: series.Total, Episodes: episodes.Total,
		})
	}
	respondOK(w, out)
}

func (s *Server) favoriteActorNames(r *http.Request, userID string) ([]string, int, error) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil || userID == "" {
		return nil, 0, nil
	}
	data, err := s.users.AllUserData(r.Context(), userID)
	if err != nil {
		return nil, 0, err
	}
	var names []string
	count := 0
	ix.ForEachPerson(func(person *model.Person) bool {
		if data[person.ID].IsFavorite {
			count++
			names = append(names, person.Name)
		}
		return true
	})
	sort.Strings(names)
	if len(names) > dashboardFavoriteLimit {
		names = names[:dashboardFavoriteLimit]
	}
	return names, count, nil
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	users, err := s.users.Users(r.Context())
	if err != nil {
		s.log.Warn("list users failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	historyUsers, err := s.users.HistoryUsers(r.Context())
	if err != nil {
		s.log.Warn("list imported users failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	items := make([]map[string]any, 0, len(users)+len(historyUsers))
	seen := make(map[string]bool, len(users)+len(historyUsers))
	for _, user := range users {
		items = append(items, map[string]any{
			"id": user.ID, "name": user.Name, "source": "local",
		})
		seen[user.ID] = true
	}
	for _, user := range historyUsers {
		if seen[user.ID] {
			continue
		}
		items = append(items, map[string]any{
			"id": user.ID, "name": user.Name, "source": "jellyfin",
			"last_login_date": user.LastLoginDate, "last_activity_date": user.LastActivityDate,
		})
	}
	respondOK(w, map[string]any{"items": items})
}

type movieUpdateRequest struct {
	UserID                string          `json:"user_id"`
	PlaybackPositionTicks *int64          `json:"playback_position_ticks"`
	Played                *bool           `json:"played"`
	IsFavorite            *bool           `json:"is_favorite"`
	PlayCount             *int            `json:"play_count"`
	LastPlayedDate        *string         `json:"last_played_date"`
	Rating                json.RawMessage `json:"rating"`
}

func (s *Server) handleMovieUpdate(w http.ResponseWriter, r *http.Request) {
	markDeprecated(w, "/api/v1/items/{id}/user-data")
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok || item.Type != model.TypeMovie {
		respondError(w, CodeNotFound)
		return
	}
	if contentType := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(contentType), "application/json") {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	var input movieUpdateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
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
	userID := strings.TrimSpace(input.UserID)
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	if !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	if input.PlaybackPositionTicks != nil && (*input.PlaybackPositionTicks < 0 ||
		*input.PlaybackPositionTicks > 7*24*3600*10_000_000) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "播放位置超出允许范围。"})
		return
	}
	if input.PlayCount != nil && (*input.PlayCount < 0 || *input.PlayCount > 1_000_000) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "播放次数超出允许范围。"})
		return
	}
	if input.LastPlayedDate != nil {
		value := strings.TrimSpace(*input.LastPlayedDate)
		if value != "" {
			parsed, parseErr := time.Parse(time.RFC3339Nano, value)
			if parseErr != nil {
				respondCode(w, CodeInvalidParam, map[string]string{"error": "最近观看时间必须是 RFC3339 格式。"})
				return
			}
			value = parsed.Format(time.RFC3339)
		}
		input.LastPlayedDate = &value
	}
	changes := userstore.UserDataPatch{
		PlaybackPositionTicks: input.PlaybackPositionTicks,
		Played:                input.Played,
		IsFavorite:            input.IsFavorite,
		PlayCount:             input.PlayCount,
		LastPlayedDate:        input.LastPlayedDate,
	}
	if input.Rating != nil {
		rating, valid := nativeRatingValue(input.Rating)
		if !valid {
			respondError(w, CodeInvalidParam)
			return
		}
		changes.RatingSet, changes.Rating = true, rating
	}
	if changes.PlaybackPositionTicks == nil && changes.Played == nil && changes.IsFavorite == nil &&
		changes.PlayCount == nil && changes.LastPlayedDate == nil && !changes.RatingSet {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "没有需要保存的字段。"})
		return
	}
	value, err := s.users.ApplyUserDataPatch(r.Context(), userID, item.ID, changes)
	if err != nil {
		s.log.Warn("update movie user data failed", "item", item.ID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	s.publishUserDataChanged(userID, item.ID, value)
	respondOK(w, movieRecord(item, value))
}

func (s *Server) dashboardUserExists(r *http.Request, userID string) bool {
	if s.users == nil {
		return false
	}
	if _, err := s.users.User(r.Context(), userID); err == nil {
		return true
	}
	if _, err := s.users.HistoryUser(r.Context(), userID); err == nil {
		return true
	}
	return false
}

func (s *Server) handleMovies(w http.ResponseWriter, r *http.Request) {
	markDeprecated(w, "/api/v1/items?type=Movie")
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	userID := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("user_id"), r.URL.Query().Get("UserId")))
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	query := r.URL.Query()
	search := strings.ToLower(strings.TrimSpace(firstNonEmpty(query.Get("q"), query.Get("search"))))
	library, year := query.Get("library"), queryInt(r, "year", 0)
	genre, studio, tag := strings.ToLower(query.Get("genre")), strings.ToLower(query.Get("studio")), strings.ToLower(query.Get("tag"))
	watched, watchedSet := movieBool(query.Get("watched"))
	favorite, favoriteSet := movieBool(query.Get("favorite"))
	_, resumeSet := movieBool(query.Get("resume"))
	status := strings.ToLower(strings.TrimSpace(query.Get("status")))
	switch status {
	case "", "watched", "resume", "unplayed":
	default:
		respondError(w, CodeInvalidParam)
		return
	}
	ratingFilter, code := parseRatingFilter(query)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	itemQuery := index.Query{Types: []string{model.TypeMovie}}
	if library != "" {
		itemQuery.LibraryIDs = []string{library}
	}
	if year != 0 {
		itemQuery.Years = []int{year}
	}
	if genre != "" {
		itemQuery.Genres = []string{genre}
	}
	if studio != "" {
		itemQuery.Studios = []string{studio}
	}
	if tag != "" {
		itemQuery.Tags = []string{tag}
	}
	candidates := make([]model.Item, 0)
	ix.ForEachMatch(itemQuery, func(ptr *model.Item) bool {
		item := *ptr
		if item.Type != model.TypeMovie {
			return true
		}
		if library != "" && item.LibraryID != library {
			return true
		}
		if year != 0 && item.ProductionYear != year {
			return true
		}
		if genre != "" && !containsFold(item.Genres, genre) {
			return true
		}
		if studio != "" && !containsFold(item.Studios, studio) {
			return true
		}
		if tag != "" && !containsFold(item.Tags, tag) {
			return true
		}
		if search != "" && !movieMatches(item, search) {
			return true
		}
		candidates = append(candidates, item)
		return true
	})
	var userData map[string]model.UserData
	if s.users != nil {
		itemIDs := make([]string, 0, len(candidates))
		for _, item := range candidates {
			itemIDs = append(itemIDs, item.ID)
		}
		var err error
		userData, err = s.users.UserDataByItemIDs(r.Context(), userID, itemIDs)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}
	items := candidates[:0]
	for _, item := range candidates {
		data := userData[item.ID]
		if watchedSet && data.Played != watched {
			continue
		}
		if favoriteSet && data.IsFavorite != favorite {
			continue
		}
		if resumeSet && (data.PlaybackPositionTicks <= 0 || data.Played) {
			continue
		}
		if !movieStatusMatches(status, data) {
			continue
		}
		if !ratingFilter.matches(data.Rating) {
			continue
		}
		items = append(items, item)
	}
	sortMovies(items, userData, query.Get("sort"), query.Get("order"))
	limit := queryInt(r, "limit", 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := queryInt(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	total := len(items)
	end := offset + limit
	if end > total {
		end = total
	}
	if offset > total {
		offset = total
	}
	out := make([]map[string]any, 0, end-offset)
	for _, item := range items[offset:end] {
		out = append(out, movieRecord(item, userData[item.ID]))
	}
	summary := map[string]int{"total": total}
	for _, item := range items {
		data := userData[item.ID]
		if data.Played {
			summary["watched"]++
		}
		if data.IsFavorite {
			summary["favorites"]++
		}
		if data.PlaybackPositionTicks > 0 && !data.Played {
			summary["resume"]++
		} else if !data.Played {
			summary["unplayed"]++
		}
	}
	respondOK(w, map[string]any{
		"items": out, "total": total, "offset": offset, "limit": limit,
		"user_id": userID, "summary": summary,
	})
}

func movieStatusMatches(status string, data model.UserData) bool {
	switch status {
	case "watched":
		return data.Played
	case "resume":
		return !data.Played && data.PlaybackPositionTicks > 0
	case "unplayed":
		return !data.Played && data.PlaybackPositionTicks <= 0
	default:
		return true
	}
}

func movieRecord(item model.Item, data model.UserData) map[string]any {
	duration := item.RuntimeTicks
	progress := float64(0)
	if data.Played {
		progress = 100
	} else if duration > 0 {
		progress = math.Min(100, float64(data.PlaybackPositionTicks)*100/float64(duration))
	}
	remaining := (duration - data.PlaybackPositionTicks) / 10_000_000
	if remaining < 0 || data.Played {
		remaining = 0
	}
	imageType := ""
	if len(item.Images) > 0 {
		imageType = item.Images[0].Type
	}
	var streams []model.MediaStream
	var bitrate int64
	if len(item.Sources) > 0 {
		streams = item.Sources[0].Streams
		bitrate = item.Sources[0].Bitrate
	}
	return map[string]any{
		"id": item.ID, "name": item.Name, "year": item.ProductionYear, "library_id": item.LibraryID,
		"sort_name": item.SortName, "original_title": item.OriginalTitle,
		"community_rating": item.CommunityRating, "overview": item.Overview,
		"runtime_ticks": duration, "container": item.Container, "bitrate": bitrate,
		"media_streams": streams, "genres": item.Genres, "studios": item.Studios, "tags": item.Tags,
		"image_type": imageType, "progress_pct": progress, "remaining_seconds": remaining,
		"user_data": data,
	}
}

func movieMatches(item model.Item, search string) bool {
	values := []string{item.Name, item.OriginalTitle}
	values = append(values, item.Genres...)
	values = append(values, item.Studios...)
	values = append(values, item.Tags...)
	for _, value := range values {
		if strings.Contains(strings.ToLower(value), search) {
			return true
		}
	}
	return false
}

func movieBool(value string) (bool, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return false, false
	}
	switch value {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

func sortMovies(items []model.Item, data map[string]model.UserData, sortBy, order string) {
	sortBy = strings.TrimSpace(sortBy)
	if sortBy == "" {
		sortBy = "recently_played"
	}
	descending := strings.EqualFold(order, "desc")
	if strings.TrimSpace(order) == "" {
		descending = sortBy != "name"
	}
	sort.SliceStable(items, func(i, j int) bool {
		left, right := items[i], items[j]
		var cmp int
		switch sortBy {
		case "name":
			cmp = strings.Compare(strings.ToLower(firstNonEmpty(left.SortName, left.Name)), strings.ToLower(firstNonEmpty(right.SortName, right.Name)))
		case "year":
			cmp = compareInt(left.ProductionYear, right.ProductionYear)
		case "added":
			cmp = compareInt64(addedAt(left), addedAt(right))
		case "progress":
			cmp = compareInt64(data[left.ID].PlaybackPositionTicks, data[right.ID].PlaybackPositionTicks)
		case "play_count":
			cmp = compareInt(data[left.ID].PlayCount, data[right.ID].PlayCount)
		case "rating":
			cmp = compareRating(data[left.ID].Rating, data[right.ID].Rating)
		default:
			cmp = strings.Compare(data[left.ID].LastPlayedDate, data[right.ID].LastPlayedDate)
		}
		if cmp == 0 {
			return left.ID < right.ID
		}
		if descending {
			return cmp > 0
		}
		return cmp < 0
	})
}

// addedAt 返回条目的入库时间。date_created 缺失或无法解析时才回退 updated_at。
func addedAt(item model.Item) int64 {
	value := strings.TrimSpace(item.DateCreated)
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.Unix()
		}
	}
	return item.UpdatedAt
}

func compareRating(left, right *float64) int {
	leftValue, rightValue := -1.0, -1.0
	if left != nil {
		leftValue = *left
	}
	if right != nil {
		rightValue = *right
	}
	switch {
	case leftValue < rightValue:
		return -1
	case leftValue > rightValue:
		return 1
	default:
		return 0
	}
}

func countValues(values []index.ValueCount) []dashboardCount {
	out := make([]dashboardCount, 0, len(values))
	for _, value := range values {
		out = append(out, dashboardCount{Name: value.Value, Count: value.Count})
	}
	return out
}

func collectItemActors(item *model.Item, counts map[string]int, names map[string]string) {
	seen := make(map[string]bool, len(item.People))
	for _, person := range item.People {
		if !strings.EqualFold(person.Type, "actor") {
			continue
		}
		key := person.PersonID
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(person.Name))
		}
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		counts[key]++
		if names[key] == "" {
			names[key] = person.Name
		}
	}
}

func buildActorCounts(counts map[string]int, names map[string]string) []dashboardCount {
	out := make([]dashboardCount, 0, len(counts))
	for key, count := range counts {
		out = append(out, dashboardCount{Name: names[key], Count: count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func topActorCounts(items []model.Item) []dashboardCount {
	counts := make(map[string]int)
	names := make(map[string]string)
	for i := range items {
		collectItemActors(&items[i], counts, names)
	}
	return buildActorCounts(counts, names)
}

func movieYearCounts(movies []model.Item) []dashboardCount {
	counts := make(map[int]int)
	for _, item := range movies {
		if item.ProductionYear > 0 {
			counts[item.ProductionYear]++
		}
	}
	out := make([]dashboardCount, 0, len(counts))
	for year, count := range counts {
		out = append(out, dashboardCount{Name: strconv.Itoa(year), Count: count})
	}
	sort.Slice(out, func(i, j int) bool { return numericName(out[i].Name) < numericName(out[j].Name) })
	return out
}

func decadeCounts(items []model.Item) []dashboardCount {
	counts := make(map[int]int)
	for _, item := range items {
		if item.ProductionYear > 0 {
			counts[item.ProductionYear/10*10]++
		}
	}
	out := make([]dashboardCount, 0, len(counts))
	for decade, count := range counts {
		out = append(out, dashboardCount{Name: strconv.Itoa(decade) + "s", Count: count})
	}
	sort.Slice(out, func(i, j int) bool { return numericName(out[i].Name) < numericName(out[j].Name) })
	return out
}

func limitCounts(values []dashboardCount, limit int) []dashboardCount {
	if len(values) > limit {
		return values[:limit]
	}
	return values
}

func ratingCounts(items []model.Item) []dashboardCount {
	buckets := []dashboardCount{{Name: "未评分"}, {Name: "0–4"}, {Name: "4–6"}, {Name: "6–8"}, {Name: "8–10"}}
	for _, item := range items {
		rating := item.CommunityRating
		switch {
		case rating <= 0:
			buckets[0].Count++
		case rating < 4:
			buckets[1].Count++
		case rating < 6:
			buckets[2].Count++
		case rating < 8:
			buckets[3].Count++
		default:
			buckets[4].Count++
		}
	}
	return buckets
}

func runtimeCounts(items []model.Item) []dashboardCount {
	buckets := []dashboardCount{{Name: "未标注"}, {Name: "< 60 分钟"}, {Name: "60–90"}, {Name: "90–120"}, {Name: "≥ 120"}}
	for _, item := range items {
		minutes := item.RuntimeTicks / 600_000_000
		switch {
		case item.RuntimeTicks <= 0:
			buckets[0].Count++
		case minutes < 60:
			buckets[1].Count++
		case minutes < 90:
			buckets[2].Count++
		case minutes < 120:
			buckets[3].Count++
		default:
			buckets[4].Count++
		}
	}
	return buckets
}

func numericName(value string) int {
	n, _ := strconv.Atoi(strings.TrimSuffix(value, "s"))
	return n
}

func compareInt(left, right int) int {
	if left < right {
		return -1
	}
	if left > right {
		return 1
	}
	return 0
}

func compareInt64(left, right int64) int {
	if left < right {
		return -1
	}
	if left > right {
		return 1
	}
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
