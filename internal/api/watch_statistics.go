package api

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/model"
)

type watchStatisticsMovie struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	WatchedMilliseconds int64  `json:"watched_milliseconds"`
}

type watchStatisticsActor struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	WatchedMilliseconds int64  `json:"watched_milliseconds"`
}

type watchStatisticsResponse struct {
	UserID string                 `json:"user_id"`
	Movies []watchStatisticsMovie `json:"movies"`
	Actors []watchStatisticsActor `json:"actors"`
}

// handleWatchStatistics 按影片和演员聚合观看时长。
//
// user_id 缺省时汇总所有用户；movies 只包含当前索引中的 Movie 条目。
// actors 只统计 Actor，使用 person ID 去重，缺失时回退到姓名。每部影片的
// 完整观看时长会分别计入该片全部演员，limit 同时限制两个列表的返回条数。
func (s *Server) handleWatchStatistics(w http.ResponseWriter, r *http.Request) {
	markDeprecated(w, "/api/v1/stats/watch")
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if value < 1 || value > 200 {
			respondError(w, CodeOutOfRange)
			return
		}
		limit = value
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(r.URL.Query().Get("UserId"))
	}
	totals, err := s.users.WatchTotals(r.Context(), userID)
	if err != nil {
		s.log.Warn("read watch totals failed", "error", err)
		respondError(w, CodeInternal)
		return
	}

	movies := make([]watchStatisticsMovie, 0, len(totals))
	actors := make(map[string]watchStatisticsActor)
	for itemID, watched := range totals {
		if watched <= 0 {
			continue
		}
		item, ok := ix.Item(itemID)
		if !ok || item.Type != model.TypeMovie {
			continue
		}
		movies = append(movies, watchStatisticsMovie{
			ID: item.ID, Name: item.Name, WatchedMilliseconds: watched,
		})
		seen := make(map[string]struct{}, len(item.People))
		for _, person := range item.People {
			if !strings.EqualFold(strings.TrimSpace(person.Type), model.RoleActor) {
				continue
			}
			personID := strings.TrimSpace(person.PersonID)
			name := strings.TrimSpace(person.Name)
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
			actor := actors[key]
			if actor.ID == "" {
				actor.ID = id
			}
			if actor.Name == "" {
				actor.Name = name
			}
			actor.WatchedMilliseconds += watched
			actors[key] = actor
		}
	}

	sort.SliceStable(movies, func(i, j int) bool {
		if movies[i].WatchedMilliseconds != movies[j].WatchedMilliseconds {
			return movies[i].WatchedMilliseconds > movies[j].WatchedMilliseconds
		}
		if movies[i].Name != movies[j].Name {
			return movies[i].Name < movies[j].Name
		}
		return movies[i].ID < movies[j].ID
	})
	actorList := make([]watchStatisticsActor, 0, len(actors))
	for _, actor := range actors {
		actorList = append(actorList, actor)
	}
	sort.SliceStable(actorList, func(i, j int) bool {
		if actorList[i].WatchedMilliseconds != actorList[j].WatchedMilliseconds {
			return actorList[i].WatchedMilliseconds > actorList[j].WatchedMilliseconds
		}
		if actorList[i].Name != actorList[j].Name {
			return actorList[i].Name < actorList[j].Name
		}
		return actorList[i].ID < actorList[j].ID
	})
	if len(movies) > limit {
		movies = movies[:limit]
	}
	if len(actorList) > limit {
		actorList = actorList[:limit]
	}
	respondOK(w, watchStatisticsResponse{
		UserID: userID, Movies: movies, Actors: actorList,
	})
}
