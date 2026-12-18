package api

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

const (
	defaultWatchStatsRankLimit = 50
	maxWatchStatsRankLimit     = 200
	minTZOffsetMinutes         = -720
	maxTZOffsetMinutes         = 840
)

type watchMonthPoint struct {
	Month      string `json:"month"`
	MovieCount int    `json:"movie_count"`
}

type watchActorRank struct {
	ActorID             string `json:"actor_id"`
	Name                string `json:"name"`
	Plays               int64  `json:"plays"`
	WatchedMilliseconds int64  `json:"watched_milliseconds"`
	MovieCount          int    `json:"movie_count"`
	IsFavorite          bool   `json:"is_favorite"`
}

type watchPublisherRank struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Plays      int64  `json:"plays"`
	MovieCount int    `json:"movie_count"`
}

type watchStatsResponse struct {
	UserID                 string               `json:"user_id"`
	LibraryIDs             []string             `json:"library_ids,omitempty"`
	TZOffsetMinutes        int                  `json:"tz_offset_minutes"`
	MovieCount             int                  `json:"movie_count"`
	WatchedMovieCount      int                  `json:"watched_movie_count"`
	FavoriteMovieCount     int                  `json:"favorite_movie_count"`
	TotalPlays             int64                `json:"total_plays"`
	NominalDurationSeconds float64              `json:"nominal_duration_seconds"`
	WatchedMilliseconds    int64                `json:"watched_milliseconds"`
	MonthlyLastPlayed      []watchMonthPoint    `json:"monthly_last_played"`
	HourlyLastPlayed       []int                `json:"hourly_last_played"`
	ActorRanking           []watchActorRank     `json:"actor_ranking"`
	PublisherRanking       []watchPublisherRank `json:"publisher_ranking"`
}

// handleWatchStats 处理 GET /api/v1/stats/watch。
//
// 权限：read。按用户与媒体库范围聚合观影轨迹统计：总片数、已看片数、收藏片数、
// 累计播放次数、名义观看时长、实际播放区间累计毫秒数、按月/24小时最后播放分布，
// 以及演员播放榜与发行商播放榜。
func (s *Server) handleWatchStats(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(query.Get("UserId"))
	}
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	if !s.dashboardUserExists(r, userID) {
		respondError(w, CodeInvalidParam)
		return
	}
	libraries := splitCSV(query.Get("library"))
	for _, libID := range libraries {
		if _, ok := s.libraryByID(libID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}
	tzOffset := 0
	if raw := strings.TrimSpace(query.Get("tz_offset")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < minTZOffsetMinutes || v > maxTZOffsetMinutes {
			respondError(w, CodeOutOfRange)
			return
		}
		tzOffset = v
	}
	rankLimit, code := nativeClampLimit(query.Get("limit"), defaultWatchStatsRankLimit, 1, maxWatchStatsRankLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}

	userData, err := s.users.AllUserData(r.Context(), userID)
	if err != nil {
		s.log.Warn("read user data for watch stats failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	watchTotals, err := s.users.WatchTotals(r.Context(), userID)
	if err != nil {
		s.log.Warn("read watch totals for watch stats failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return
	}

	loc := time.FixedZone("client", tzOffset*60)
	monthCounts := make(map[string]int)
	hourly := make([]int, 24)

	type actorAgg struct {
		id         string
		name       string
		plays      int64
		watchedMS  int64
		movieCount int
		isFavorite bool
	}
	type pubAgg struct {
		key        string
		name       string
		plays      int64
		movieCount int
	}
	actors := make(map[string]*actorAgg)
	publishers := make(map[string]*pubAgg)

	resp := watchStatsResponse{
		UserID:           userID,
		LibraryIDs:       libraries,
		TZOffsetMinutes:  tzOffset,
		HourlyLastPlayed: hourly,
	}

	ix.ForEachMatch(index.Query{
		LibraryIDs: libraries,
		Types:      []string{model.TypeMovie},
	}, func(item *model.Item) bool {
		if item.Type != model.TypeMovie {
			return true
		}
		resp.MovieCount++
		ud := userData[item.ID]
		watchedMS := watchTotals[item.ID]
		resp.WatchedMilliseconds += watchedMS
		if ud.IsFavorite {
			resp.FavoriteMovieCount++
		}
		plays := int64(max(0, ud.PlayCount))
		if plays > 0 || ud.Played {
			resp.WatchedMovieCount++
		}
		resp.TotalPlays += plays
		if item.RuntimeTicks > 0 && plays > 0 {
			resp.NominalDurationSeconds += (float64(item.RuntimeTicks) / 10_000_000.0) * float64(plays)
		}

		seenActors := make(map[string]struct{}, len(item.People))
		for _, credit := range item.People {
			if !strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
				continue
			}
			actorID := strings.TrimSpace(credit.PersonID)
			name := strings.TrimSpace(credit.Name)
			if actorID == "" {
				if name == "" {
					continue
				}
				actorID = name
			}
			if _, dup := seenActors[actorID]; dup {
				continue
			}
			seenActors[actorID] = struct{}{}
			acc := actors[actorID]
			if acc == nil {
				if p, ok := ix.Person(actorID); ok && p.Name != "" {
					name = p.Name
				}
				acc = &actorAgg{
					id:         actorID,
					name:       name,
					isFavorite: userData[actorID].IsFavorite,
				}
				actors[actorID] = acc
			}
			acc.movieCount++
			acc.plays += plays
			acc.watchedMS += watchedMS
		}

		if pubName := extractItemPublisher(*item); pubName != "" {
			key := strings.ToLower(strings.Join(strings.Fields(pubName), ""))
			if key != "" {
				agg := publishers[key]
				if agg == nil {
					agg = &pubAgg{key: key, name: pubName}
					publishers[key] = agg
				}
				agg.movieCount++
				agg.plays += plays
			}
		}

		if playedAt, ok := parseStaleTime(ud.LastPlayedDate); ok {
			localTime := playedAt.In(loc)
			monthKey := fmt.Sprintf("%04d-%02d", localTime.Year(), int(localTime.Month()))
			monthCounts[monthKey]++
			hour := localTime.Hour()
			if hour >= 0 && hour < 24 {
				hourly[hour]++
			}
		}
		return true
	})

	resp.NominalDurationSeconds = roundDecimals(resp.NominalDurationSeconds, 2)

	months := make([]string, 0, len(monthCounts))
	for m := range monthCounts {
		months = append(months, m)
	}
	sort.Strings(months)
	resp.MonthlyLastPlayed = make([]watchMonthPoint, 0, len(months))
	for _, m := range months {
		resp.MonthlyLastPlayed = append(resp.MonthlyLastPlayed, watchMonthPoint{
			Month:      m,
			MovieCount: monthCounts[m],
		})
	}

	actorList := make([]watchActorRank, 0, len(actors))
	for _, acc := range actors {
		if acc.plays <= 0 && acc.watchedMS <= 0 {
			continue
		}
		actorList = append(actorList, watchActorRank{
			ActorID:             acc.id,
			Name:                acc.name,
			Plays:               acc.plays,
			WatchedMilliseconds: acc.watchedMS,
			MovieCount:          acc.movieCount,
			IsFavorite:          acc.isFavorite,
		})
	}
	sort.SliceStable(actorList, func(i, j int) bool {
		if actorList[i].Plays != actorList[j].Plays {
			return actorList[i].Plays > actorList[j].Plays
		}
		if actorList[i].WatchedMilliseconds != actorList[j].WatchedMilliseconds {
			return actorList[i].WatchedMilliseconds > actorList[j].WatchedMilliseconds
		}
		if actorList[i].Name != actorList[j].Name {
			return actorList[i].Name < actorList[j].Name
		}
		return actorList[i].ActorID < actorList[j].ActorID
	})
	if len(actorList) > rankLimit {
		actorList = actorList[:rankLimit]
	}
	resp.ActorRanking = actorList

	pubList := make([]watchPublisherRank, 0, len(publishers))
	for _, agg := range publishers {
		if agg.plays <= 0 {
			continue
		}
		pubList = append(pubList, watchPublisherRank{
			Key:        agg.key,
			Name:       agg.name,
			Plays:      agg.plays,
			MovieCount: agg.movieCount,
		})
	}
	sort.SliceStable(pubList, func(i, j int) bool {
		if pubList[i].Plays != pubList[j].Plays {
			return pubList[i].Plays > pubList[j].Plays
		}
		if pubList[i].Name != pubList[j].Name {
			return pubList[i].Name < pubList[j].Name
		}
		return pubList[i].Key < pubList[j].Key
	})
	if len(pubList) > rankLimit {
		pubList = pubList[:rankLimit]
	}
	resp.PublisherRanking = pubList

	respondOK(w, resp)
}

// extractItemPublisher 提取影片的发行商：优先读取标签中的“发行商：/发行商:”，其次回退首个工作室。
func extractItemPublisher(item model.Item) string {
	for _, raw := range item.Tags {
		tag := strings.TrimSpace(raw)
		for _, prefix := range []string{"发行商：", "发行商:"} {
			if strings.HasPrefix(tag, prefix) {
				if value := strings.TrimSpace(strings.TrimPrefix(tag, prefix)); value != "" {
					return value
				}
			}
		}
	}
	for _, studio := range item.Studios {
		if value := strings.TrimSpace(studio); value != "" {
			return value
		}
	}
	return ""
}
