package api

import (
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

const (
	defaultActorRankingPlayCountWeight      = 0.50
	defaultActorRankingWatchedMinutesWeight = 0.35
	defaultActorRankingMovieCountWeight     = 0.15
	defaultActorRankingLimit                = 20
	maxActorRankingLimit                    = 200
)

type actorRankingWeights struct {
	PlayCount      float64 `json:"play_count"`
	WatchedMinutes float64 `json:"watched_minutes"`
	MovieCount     float64 `json:"movie_count"`
}

type actorRankingSummary struct {
	TotalActors              int     `json:"total_actors"`
	ActiveActors             int     `json:"active_actors"`
	FavoriteActors           int     `json:"favorite_actors"`
	TotalMovies              int     `json:"total_movies"`
	TotalPlayCount           int     `json:"total_play_count"`
	TotalWatchedMilliseconds int64   `json:"total_watched_milliseconds"`
	TotalWatchedMinutes      float64 `json:"total_watched_minutes"`
	TotalWatchedHours        float64 `json:"total_watched_hours"`
}

type actorRankingItem struct {
	Rank                int                 `json:"rank"`
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	OriginalName        string              `json:"original_name,omitempty"`
	Overview            string              `json:"overview,omitempty"`
	BirthDate           string              `json:"birth_date,omitempty"`
	Gender              string              `json:"gender,omitempty"`
	Tags                []string            `json:"tags,omitempty"`
	UpdatedAt           int64               `json:"updated_at,omitempty"`
	HasImage            bool                `json:"has_image"`
	IsFavorite          bool                `json:"is_favorite"`
	MovieCount          int                 `json:"movie_count"`
	PlayedMovieCount    int                 `json:"played_movie_count"`
	FavoriteMovieCount  int                 `json:"favorite_movie_count"`
	PlayCount           int                 `json:"play_count"`
	WatchedMilliseconds int64               `json:"watched_milliseconds"`
	WatchedMinutes      float64             `json:"watched_minutes"`
	WatchedHours        float64             `json:"watched_hours"`
	AverageRating       float64             `json:"average_rating,omitempty"`
	LastPlayedDate      string              `json:"last_played_date,omitempty"`
	Score               float64             `json:"score"`
	ScoreBreakdown      actorRankingWeights `json:"score_breakdown"`
}

type actorRankingResponse struct {
	UserID     string              `json:"user_id"`
	LibraryIDs []string            `json:"library_ids,omitempty"`
	Weights    actorRankingWeights `json:"weights"`
	Sort       string              `json:"sort"`
	Order      string              `json:"order"`
	Total      int                 `json:"total"`
	Limit      int                 `json:"limit"`
	Offset     int                 `json:"offset"`
	Page       int                 `json:"page"`
	TotalPages int                 `json:"total_pages"`
	HasMore    bool                `json:"has_more"`
	Summary    actorRankingSummary `json:"summary"`
	Items      []actorRankingItem  `json:"items"`
}

type actorRankingParams struct {
	userID        string
	libraryIDs    []string
	search        string
	favorite      *bool
	onlyWatched   bool
	onlyUnwatched bool
	minPlays      int
	minMovies     int
	weights       actorRankingWeights
	sortBy        string
	order         string
	limit         int
	offset        int
}

type actorRankingAccumulator struct {
	item           actorRankingItem
	exactMinutes   float64
	ratingSum      float64
	ratedMovies    int
	movieItemIDs   []string
	normalizedName string
}

// handlePeopleRankings 处理 GET /api/v1/people/rankings。
//
// 权限：read。按演员聚合影片数量、播放次数、观看时长（毫秒/分钟/小时）、
// 已看/收藏数、最近播放时间与加权热度评分，支持自定义权重、多维筛选与分页查询。
func (s *Server) handlePeopleRankings(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	params, code := parseActorRankingParams(r.URL.Query())
	if code != CodeOK {
		respondError(w, code)
		return
	}
	watchTotals, err := s.users.WatchTotals(r.Context(), params.userID)
	if err != nil {
		s.log.Warn("read actor ranking watch totals failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	playbackSummaries, err := s.users.ItemPlaybackSummaries(r.Context(), params.userID)
	if err != nil {
		s.log.Warn("read actor ranking playback summaries failed", "error", err)
		respondError(w, CodeInternal)
		return
	}

	actors := make(map[string]*actorRankingAccumulator)
	movieStats := make(map[string]struct {
		playCount int
		watchedMS int64
	})

	ix.ForEachMatch(index.Query{
		LibraryIDs: params.libraryIDs,
		Types:      []string{model.TypeMovie},
	}, func(item *model.Item) bool {
		if item.Type != model.TypeMovie {
			return true
		}
		pb := playbackSummaries[item.ID]
		watchedMS := watchTotals[item.ID]
		seen := make(map[string]struct{}, len(item.People))
		for _, credit := range item.People {
			if !strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
				continue
			}
			personID := strings.TrimSpace(credit.PersonID)
			name := strings.TrimSpace(credit.Name)
			key := "id:" + personID
			id := personID
			if personID == "" {
				if name == "" {
					continue
				}
				id = name
				key = "name:" + strings.ToLower(name)
			}
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}

			acc, exists := actors[key]
			if !exists {
				acc = &actorRankingAccumulator{
					item: actorRankingItem{
						ID:   id,
						Name: name,
					},
				}
				if personID != "" {
					if person, ok := ix.Person(personID); ok {
						if person.Name != "" {
							acc.item.Name = person.Name
						}
						acc.item.OriginalName = person.OriginalName
						acc.item.Overview = person.Overview
						acc.item.BirthDate = person.BirthDate
						acc.item.Gender = person.Gender
						if len(person.Tags) > 0 {
							acc.item.Tags = append([]string(nil), person.Tags...)
						}
						acc.item.UpdatedAt = person.UpdatedAt
						acc.item.HasImage = strings.TrimSpace(person.ImagePath) != ""
					}
					acc.item.IsFavorite = playbackSummaries[personID].IsFavorite
				}
				acc.normalizedName = strings.ToLower(acc.item.Name)
				actors[key] = acc
			} else if acc.item.Name == "" && name != "" {
				acc.item.Name = name
				acc.normalizedName = strings.ToLower(name)
			}

			acc.item.MovieCount++
			if pb.Played {
				acc.item.PlayedMovieCount++
			}
			if pb.IsFavorite {
				acc.item.FavoriteMovieCount++
			}
			acc.item.PlayCount += pb.PlayCount
			acc.item.WatchedMilliseconds += watchedMS
			if item.CommunityRating > 0 {
				acc.ratingSum += item.CommunityRating
				acc.ratedMovies++
			}
			if pb.LastPlayedDate != "" && pb.LastPlayedDate > acc.item.LastPlayedDate {
				acc.item.LastPlayedDate = pb.LastPlayedDate
			}
			acc.movieItemIDs = append(acc.movieItemIDs, item.ID)
		}
		if len(seen) > 0 {
			movieStats[item.ID] = struct {
				playCount int
				watchedMS int64
			}{playCount: pb.PlayCount, watchedMS: watchedMS}
		}
		return true
	})

	maxPlayCount := 0
	maxWatchedMinutes := 0.0
	maxMovieCount := 0
	for _, acc := range actors {
		acc.exactMinutes = float64(acc.item.WatchedMilliseconds) / 60_000.0
		acc.item.WatchedMinutes = roundDecimals(acc.exactMinutes, 2)
		acc.item.WatchedHours = roundDecimals(float64(acc.item.WatchedMilliseconds)/3_600_000.0, 2)
		if acc.ratedMovies > 0 {
			acc.item.AverageRating = roundDecimals(acc.ratingSum/float64(acc.ratedMovies), 2)
		}
		if acc.item.PlayCount > maxPlayCount {
			maxPlayCount = acc.item.PlayCount
		}
		if acc.exactMinutes > maxWatchedMinutes {
			maxWatchedMinutes = acc.exactMinutes
		}
		if acc.item.MovieCount > maxMovieCount {
			maxMovieCount = acc.item.MovieCount
		}
	}

	searchLower := strings.ToLower(params.search)
	matched := make([]*actorRankingAccumulator, 0, len(actors))
	for _, acc := range actors {
		playNorm := 0.0
		if maxPlayCount > 0 {
			playNorm = float64(acc.item.PlayCount) / float64(maxPlayCount)
		}
		minutesNorm := 0.0
		if maxWatchedMinutes > 0 {
			minutesNorm = acc.exactMinutes / maxWatchedMinutes
		}
		movieNorm := 0.0
		if maxMovieCount > 0 {
			movieNorm = float64(acc.item.MovieCount) / float64(maxMovieCount)
		}
		playPart := 100.0 * params.weights.PlayCount * playNorm
		minutesPart := 100.0 * params.weights.WatchedMinutes * minutesNorm
		moviePart := 100.0 * params.weights.MovieCount * movieNorm
		acc.item.Score = roundDecimals(playPart+minutesPart+moviePart, 4)
		acc.item.ScoreBreakdown = actorRankingWeights{
			PlayCount:      roundDecimals(playPart, 4),
			WatchedMinutes: roundDecimals(minutesPart, 4),
			MovieCount:     roundDecimals(moviePart, 4),
		}

		if searchLower != "" &&
			!strings.Contains(acc.normalizedName, searchLower) &&
			!strings.Contains(strings.ToLower(acc.item.OriginalName), searchLower) {
			continue
		}
		if params.favorite != nil && acc.item.IsFavorite != *params.favorite {
			continue
		}
		if params.onlyWatched && acc.item.PlayCount <= 0 && acc.item.WatchedMilliseconds <= 0 {
			continue
		}
		if params.onlyUnwatched && (acc.item.PlayCount > 0 || acc.item.PlayedMovieCount > 0 || acc.item.WatchedMilliseconds > 0) {
			continue
		}
		if acc.item.PlayCount < params.minPlays {
			continue
		}
		if acc.item.MovieCount < params.minMovies {
			continue
		}
		matched = append(matched, acc)
	}

	sortActorRankings(matched, params.sortBy, params.order)

	summary := actorRankingSummary{
		TotalActors: len(matched),
	}
	uniqueMovies := make(map[string]struct{}, len(movieStats))
	for position, acc := range matched {
		acc.item.Rank = position + 1
		if acc.item.PlayCount > 0 || acc.item.WatchedMilliseconds > 0 {
			summary.ActiveActors++
		}
		if acc.item.IsFavorite {
			summary.FavoriteActors++
		}
		for _, itemID := range acc.movieItemIDs {
			if _, seen := uniqueMovies[itemID]; seen {
				continue
			}
			uniqueMovies[itemID] = struct{}{}
			summary.TotalMovies++
			ms := movieStats[itemID]
			summary.TotalPlayCount += ms.playCount
			summary.TotalWatchedMilliseconds += ms.watchedMS
		}
	}
	summary.TotalWatchedMinutes = roundDecimals(float64(summary.TotalWatchedMilliseconds)/60_000.0, 2)
	summary.TotalWatchedHours = roundDecimals(float64(summary.TotalWatchedMilliseconds)/3_600_000.0, 2)

	total := len(matched)
	totalPages := 0
	if total > 0 {
		totalPages = (total + params.limit - 1) / params.limit
	}
	pageItems := make([]actorRankingItem, 0)
	hasMore := false
	if params.offset < total {
		end := min(params.offset+params.limit, total)
		pageItems = make([]actorRankingItem, 0, end-params.offset)
		for _, acc := range matched[params.offset:end] {
			pageItems = append(pageItems, acc.item)
		}
		hasMore = end < total
	}

	respondOK(w, actorRankingResponse{
		UserID:     params.userID,
		LibraryIDs: params.libraryIDs,
		Weights: actorRankingWeights{
			PlayCount:      roundDecimals(params.weights.PlayCount, 4),
			WatchedMinutes: roundDecimals(params.weights.WatchedMinutes, 4),
			MovieCount:     roundDecimals(params.weights.MovieCount, 4),
		},
		Sort:       params.sortBy,
		Order:      params.order,
		Total:      total,
		Limit:      params.limit,
		Offset:     params.offset,
		Page:       params.offset/params.limit + 1,
		TotalPages: totalPages,
		HasMore:    hasMore,
		Summary:    summary,
		Items:      pageItems,
	})
}

func parseActorRankingParams(query url.Values) (actorRankingParams, int) {
	params := actorRankingParams{
		userID:     strings.TrimSpace(query.Get("user_id")),
		libraryIDs: splitCSV(query.Get("library")),
		search:     strings.TrimSpace(query.Get("q")),
		limit:      defaultActorRankingLimit,
	}
	if params.userID == "" {
		params.userID = strings.TrimSpace(query.Get("UserId"))
	}
	if query.Has("offset") && query.Has("page") {
		return params, CodePaginationConflict
	}
	limit, code := nativeClampLimit(query.Get("limit"), defaultActorRankingLimit, 1, maxActorRankingLimit)
	if code != CodeOK {
		return params, code
	}
	params.limit = limit

	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if value < 0 {
			return params, CodeOutOfRange
		}
		params.offset = value
	} else if raw := strings.TrimSpace(query.Get("page")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if value < 1 {
			return params, CodeOutOfRange
		}
		params.offset = (value - 1) * params.limit
	}

	favorite, code := nativeOptionalQueryBool(query, "favorite")
	if code != CodeOK {
		return params, code
	}
	params.favorite = favorite

	onlyWatched, code := nativeOptionalQueryBool(query, "only_watched")
	if code != CodeOK {
		return params, code
	}
	if onlyWatched != nil {
		params.onlyWatched = *onlyWatched
	}
	onlyUnwatched, code := nativeOptionalQueryBool(query, "only_unwatched")
	if code != CodeOK {
		return params, code
	}
	if onlyUnwatched != nil {
		params.onlyUnwatched = *onlyUnwatched
	}
	if params.onlyWatched && params.onlyUnwatched {
		return params, CodeInvalidParam
	}

	if raw := strings.TrimSpace(query.Get("min_plays")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if value < 0 {
			return params, CodeOutOfRange
		}
		params.minPlays = value
	}
	if raw := strings.TrimSpace(query.Get("min_movies")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if value < 0 {
			return params, CodeOutOfRange
		}
		params.minMovies = value
	}

	weights, code := parseActorRankingWeights(query)
	if code != CodeOK {
		return params, code
	}
	params.weights = weights

	sortBy := strings.ToLower(strings.TrimSpace(query.Get("sort")))
	switch sortBy {
	case "", "score":
		sortBy = "score"
	case "play_count", "movie_count", "played_movie_count", "favorite_movie_count", "last_played", "name":
	case "watched_minutes", "watched_hours", "watched_milliseconds":
		sortBy = "watched_minutes"
	default:
		return params, CodeInvalidParam
	}
	params.sortBy = sortBy

	order := strings.ToLower(strings.TrimSpace(query.Get("order")))
	switch order {
	case "":
		if sortBy == "name" {
			order = "asc"
		} else {
			order = "desc"
		}
	case "asc", "desc":
	default:
		return params, CodeInvalidParam
	}
	params.order = order
	return params, CodeOK
}

func parseActorRankingWeights(query url.Values) (actorRankingWeights, int) {
	wPlay, code := parseNonNegativeWeight(query.Get("play_count_weight"), defaultActorRankingPlayCountWeight)
	if code != CodeOK {
		return actorRankingWeights{}, code
	}
	wMinutes, code := parseNonNegativeWeight(query.Get("watched_minutes_weight"), defaultActorRankingWatchedMinutesWeight)
	if code != CodeOK {
		return actorRankingWeights{}, code
	}
	wMovies, code := parseNonNegativeWeight(query.Get("movie_count_weight"), defaultActorRankingMovieCountWeight)
	if code != CodeOK {
		return actorRankingWeights{}, code
	}
	total := wPlay + wMinutes + wMovies
	if total <= 0 || math.IsNaN(total) || math.IsInf(total, 0) {
		return actorRankingWeights{}, CodeOutOfRange
	}
	return actorRankingWeights{
		PlayCount:      wPlay / total,
		WatchedMinutes: wMinutes / total,
		MovieCount:     wMovies / total,
	}, CodeOK
}

func parseNonNegativeWeight(raw string, fallback float64) (float64, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, CodeOK
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, CodeInvalidParam
	}
	if value < 0 {
		return 0, CodeOutOfRange
	}
	return value, CodeOK
}

func sortActorRankings(items []*actorRankingAccumulator, sortBy, order string) {
	asc := order == "asc"
	sort.SliceStable(items, func(i, j int) bool {
		left, right := items[i], items[j]
		var cmp int
		switch sortBy {
		case "play_count":
			cmp = compareInt(left.item.PlayCount, right.item.PlayCount)
		case "watched_minutes":
			cmp = compareInt64(left.item.WatchedMilliseconds, right.item.WatchedMilliseconds)
		case "movie_count":
			cmp = compareInt(left.item.MovieCount, right.item.MovieCount)
		case "played_movie_count":
			cmp = compareInt(left.item.PlayedMovieCount, right.item.PlayedMovieCount)
		case "favorite_movie_count":
			cmp = compareInt(left.item.FavoriteMovieCount, right.item.FavoriteMovieCount)
		case "last_played":
			cmp = strings.Compare(left.item.LastPlayedDate, right.item.LastPlayedDate)
		case "name":
			cmp = strings.Compare(left.normalizedName, right.normalizedName)
			if cmp == 0 {
				cmp = strings.Compare(left.item.Name, right.item.Name)
			}
		default:
			cmp = compareFloat(left.item.Score, right.item.Score)
		}
		if cmp != 0 {
			if asc {
				return cmp < 0
			}
			return cmp > 0
		}
		if c := compareFloat(left.item.Score, right.item.Score); c != 0 {
			return c > 0
		}
		if c := compareInt(left.item.PlayCount, right.item.PlayCount); c != 0 {
			return c > 0
		}
		if c := compareInt64(left.item.WatchedMilliseconds, right.item.WatchedMilliseconds); c != 0 {
			return c > 0
		}
		if c := compareInt(left.item.MovieCount, right.item.MovieCount); c != 0 {
			return c > 0
		}
		if left.normalizedName != right.normalizedName {
			return left.normalizedName < right.normalizedName
		}
		if left.item.Name != right.item.Name {
			return left.item.Name < right.item.Name
		}
		return left.item.ID < right.item.ID
	})
}

func compareFloat(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func roundDecimals(value float64, decimals int) float64 {
	factor := math.Pow10(decimals)
	return math.Round(value*factor) / factor
}
