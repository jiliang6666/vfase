package api

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

const (
	defaultStaleInactiveDays = 180
	minStaleInactiveDays     = 1
	maxStaleInactiveDays     = 3650
	defaultStaleLimit        = 50
	maxStaleLimit            = 200
)

type staleProfileSource string

const (
	staleProfileFavorites staleProfileSource = "favorites"
	staleProfileWatched   staleProfileSource = "watched"
	staleProfileBoth      staleProfileSource = "both"
	staleProfileAuto      staleProfileSource = "auto"
)

type staleCommonParams struct {
	userID             string
	libraryIDs         []string
	inactiveDays       int
	includeNeverPlayed bool
	excludeFavorites   bool
	excludeFavActors   bool
	excludeFavMovieAct bool
	maxAffinity        *float64
	profileSource      staleProfileSource
	minMovies          int
	search             string
	sortBy             string
	order              string
	limit              int
	offset             int
}

type staleMovieEntry struct {
	Item           itemView             `json:"item"`
	SizeBytes      int64                `json:"size_bytes"`
	NeverPlayed    bool                 `json:"never_played"`
	InactiveDays   int                  `json:"inactive_days"`
	LastPlayedDate string               `json:"last_played_date,omitempty"`
	AddedDate      string               `json:"added_date,omitempty"`
	AffinityScore  *float64             `json:"affinity_score,omitempty"`
	Affinity       *index.AffinityScore `json:"affinity,omitempty"`
	ColdScore      float64              `json:"cold_score"`
	Reasons        []string             `json:"reasons,omitempty"`
}

type staleMoviesSummary struct {
	Total             int   `json:"total"`
	NeverPlayedCount  int   `json:"never_played_count"`
	ReclaimableBytes  int64 `json:"reclaimable_bytes"`
	ProfileSeedCount  int   `json:"profile_seed_count"`
	FavoriteActorSeed int   `json:"favorite_actor_seed_count"`
}

type staleMoviesResponse struct {
	UserID           string             `json:"user_id"`
	LibraryIDs       []string           `json:"library_ids,omitempty"`
	ProfileSource    string             `json:"profile_source"`
	EffectiveProfile string             `json:"effective_profile"`
	HasProfile       bool               `json:"has_profile"`
	InactiveDays     int                `json:"inactive_days"`
	Sort             string             `json:"sort"`
	Order            string             `json:"order"`
	Total            int                `json:"total"`
	Limit            int                `json:"limit"`
	Offset           int                `json:"offset"`
	HasMore          bool               `json:"has_more"`
	Summary          staleMoviesSummary `json:"summary"`
	Items            []staleMovieEntry  `json:"items"`
}

type staleActorEntry struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	OriginalName        string   `json:"original_name,omitempty"`
	HasImage            bool     `json:"has_image"`
	IsFavorite          bool     `json:"is_favorite"`
	MovieCount          int      `json:"movie_count"`
	PlayedMovieCount    int      `json:"played_movie_count"`
	FavoriteMovieCount  int      `json:"favorite_movie_count"`
	PlayCount           int      `json:"play_count"`
	WatchedMilliseconds int64    `json:"watched_milliseconds"`
	TotalSizeBytes      int64    `json:"total_size_bytes"`
	NeverPlayed         bool     `json:"never_played"`
	InactiveDays        int      `json:"inactive_days"`
	LastPlayedDate      string   `json:"last_played_date,omitempty"`
	LatestAddedDate     string   `json:"latest_added_date,omitempty"`
	AffinityScore       *float64 `json:"affinity_score,omitempty"`
	MaxMovieAffinity    *float64 `json:"max_movie_affinity,omitempty"`
	ColdScore           float64  `json:"cold_score"`
	Reasons             []string `json:"reasons,omitempty"`
}

type staleActorsSummary struct {
	TotalActors       int   `json:"total_actors"`
	NeverPlayedActors int   `json:"never_played_actors"`
	TotalMovies       int   `json:"total_movies"`
	ReclaimableBytes  int64 `json:"reclaimable_bytes"`
	ProfileSeedCount  int   `json:"profile_seed_count"`
	FavoriteActorSeed int   `json:"favorite_actor_seed_count"`
}

type staleActorsResponse struct {
	UserID           string             `json:"user_id"`
	LibraryIDs       []string           `json:"library_ids,omitempty"`
	ProfileSource    string             `json:"profile_source"`
	EffectiveProfile string             `json:"effective_profile"`
	HasProfile       bool               `json:"has_profile"`
	InactiveDays     int                `json:"inactive_days"`
	Sort             string             `json:"sort"`
	Order            string             `json:"order"`
	Total            int                `json:"total"`
	Limit            int                `json:"limit"`
	Offset           int                `json:"offset"`
	HasMore          bool               `json:"has_more"`
	Summary          staleActorsSummary `json:"summary"`
	Items            []staleActorEntry  `json:"items"`
}

// handleStaleMovies 处理 GET /api/v1/movies/stale。
//
// 权限：read。找出长时间未观看（含入库久未播放）且与用户最爱画像匹配度较低的影片，
// 返回可回收体积、亲和度分项、综合冷门分与可读原因，便于媒体库盘点与瘦身清理。
func (s *Server) handleStaleMovies(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	params, code := s.parseStaleParams(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userData, err := s.users.AllUserData(r.Context(), params.userID)
	if err != nil {
		s.log.Warn("read user data for stale movies failed", "user_id", params.userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	watchTotals, err := s.users.WatchTotals(r.Context(), params.userID)
	if err != nil {
		s.log.Warn("read watch totals for stale movies failed", "user_id", params.userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	now := time.Now().UTC()
	seeds, favActors, effectiveProfile := buildStaleProfileInputs(ix, userData, params.profileSource)
	affinities := ix.WithSimilarityWeights(s.currentSettings().Similarity).ScoreProfileAffinity(seeds, index.ProfileAffinityOptions{
		LibraryIDs:       params.libraryIDs,
		FavoriteActorIDs: favActors,
	})
	hasProfile := len(affinities) > 0

	searchLower := strings.ToLower(params.search)
	matched := make([]staleMovieEntry, 0)
	summary := staleMoviesSummary{
		ProfileSeedCount:  len(seeds),
		FavoriteActorSeed: len(favActors),
	}

	ix.ForEachMatch(index.Query{
		LibraryIDs: params.libraryIDs,
		Types:      []string{model.TypeMovie},
	}, func(item *model.Item) bool {
		if item.Type != model.TypeMovie {
			return true
		}
		if searchLower != "" &&
			!strings.Contains(strings.ToLower(item.Name), searchLower) &&
			!strings.Contains(strings.ToLower(item.OriginalTitle), searchLower) {
			return true
		}
		ud := userData[item.ID]
		if params.excludeFavorites && ud.IsFavorite {
			return true
		}
		if params.excludeFavActors && itemHasAnyActor(*item, favActors) {
			return true
		}
		neverPlayed, inactiveDays, addedStr, ok := evaluateMovieStaleness(*item, ud, now, params.inactiveDays, params.includeNeverPlayed)
		if !ok {
			return true
		}
		var affPtr *index.AffinityScore
		var affScorePtr *float64
		affVal := 0.0
		if hasProfile {
			if aff, exists := affinities[item.ID]; exists {
				copyAff := aff
				affPtr = &copyAff
				val := copyAff.Score
				affScorePtr = &val
				affVal = val
			}
			if params.maxAffinity != nil && affVal > *params.maxAffinity {
				return true
			}
		}

		sizeBytes := diagnosticItemSize(*item)
		cold := computeColdScore(inactiveDays, params.inactiveDays, affVal, hasProfile)
		view := viewItem(*item)
		udCopy := ud
		udCopy.UserID = params.userID
		udCopy.ItemID = item.ID
		if watched, ok := watchTotals[item.ID]; ok {
			udCopy.WatchedMilliseconds = watched
		}
		view.UserData = &udCopy
		canDelete := s.nativeCanDelete(r, *item)
		view.CanDelete = &canDelete

		reasons := buildStaleMovieReasons(neverPlayed, inactiveDays, affScorePtr, affPtr)
		matched = append(matched, staleMovieEntry{
			Item:           view,
			SizeBytes:      sizeBytes,
			NeverPlayed:    neverPlayed,
			InactiveDays:   inactiveDays,
			LastPlayedDate: ud.LastPlayedDate,
			AddedDate:      addedStr,
			AffinityScore:  affScorePtr,
			Affinity:       affPtr,
			ColdScore:      cold,
			Reasons:        reasons,
		})
		summary.Total++
		if neverPlayed {
			summary.NeverPlayedCount++
		}
		summary.ReclaimableBytes += sizeBytes
		return true
	})

	sortStaleMovies(matched, params.sortBy, params.order)
	total := len(matched)
	pageItems := []staleMovieEntry{}
	hasMore := false
	if params.offset < total {
		end := min(params.offset+params.limit, total)
		pageItems = matched[params.offset:end]
		hasMore = end < total
	}
	respondOK(w, staleMoviesResponse{
		UserID:           params.userID,
		LibraryIDs:       params.libraryIDs,
		ProfileSource:    string(params.profileSource),
		EffectiveProfile: effectiveProfile,
		HasProfile:       hasProfile,
		InactiveDays:     params.inactiveDays,
		Sort:             params.sortBy,
		Order:            params.order,
		Total:            total,
		Limit:            params.limit,
		Offset:           params.offset,
		HasMore:          hasMore,
		Summary:          summary,
		Items:            pageItems,
	})
}

// handleStalePeople 处理 GET /api/v1/people/stale。
//
// 权限：read。按演员聚合参演影片的最近观看时间、磁盘占用与最爱画像匹配度，
// 找出长时间未观看且与用户最爱画像匹配度较低的演员。
func (s *Server) handleStalePeople(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	params, code := s.parseStaleParams(r, true)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userData, err := s.users.AllUserData(r.Context(), params.userID)
	if err != nil {
		s.log.Warn("read user data for stale people failed", "user_id", params.userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	watchTotals, err := s.users.WatchTotals(r.Context(), params.userID)
	if err != nil {
		s.log.Warn("read watch totals for stale people failed", "user_id", params.userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	now := time.Now().UTC()
	seeds, favActors, effectiveProfile := buildStaleProfileInputs(ix, userData, params.profileSource)
	affinities := ix.WithSimilarityWeights(s.currentSettings().Similarity).ScoreProfileAffinity(seeds, index.ProfileAffinityOptions{
		LibraryIDs:       params.libraryIDs,
		FavoriteActorIDs: favActors,
	})
	hasProfile := len(affinities) > 0

	type actorAcc struct {
		entry          staleActorEntry
		normalizedName string
		lastPlayedAt   time.Time
		latestAddedAt  time.Time
		affSum         float64
		affCount       int
		maxAff         float64
		movieIDs       []string
	}
	actors := make(map[string]*actorAcc)
	movieSizes := make(map[string]int64)

	ix.ForEachMatch(index.Query{
		LibraryIDs: params.libraryIDs,
		Types:      []string{model.TypeMovie},
	}, func(item *model.Item) bool {
		if item.Type != model.TypeMovie {
			return true
		}
		ud := userData[item.ID]
		watchedMS := watchTotals[item.ID]
		sizeBytes := diagnosticItemSize(*item)
		playedAt, hasPlayedAt := parseStaleTime(ud.LastPlayedDate)
		addedAt, addedStr := resolveItemAddedTime(*item)
		aff, hasAff := affinities[item.ID]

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
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}

			acc, exists := actors[key]
			if !exists {
				acc = &actorAcc{
					entry: staleActorEntry{
						ID:   id,
						Name: name,
					},
				}
				if personID != "" {
					if person, ok := ix.Person(personID); ok {
						if person.Name != "" {
							acc.entry.Name = person.Name
						}
						acc.entry.OriginalName = person.OriginalName
						acc.entry.HasImage = strings.TrimSpace(person.ImagePath) != ""
					}
					acc.entry.IsFavorite = userData[personID].IsFavorite
				}
				acc.normalizedName = strings.ToLower(acc.entry.Name)
				actors[key] = acc
			}
			acc.entry.MovieCount++
			if ud.Played {
				acc.entry.PlayedMovieCount++
			}
			if ud.IsFavorite {
				acc.entry.FavoriteMovieCount++
			}
			acc.entry.PlayCount += ud.PlayCount
			acc.entry.WatchedMilliseconds += watchedMS
			acc.entry.TotalSizeBytes += sizeBytes
			if hasPlayedAt && (acc.lastPlayedAt.IsZero() || playedAt.After(acc.lastPlayedAt)) {
				acc.lastPlayedAt = playedAt
				acc.entry.LastPlayedDate = ud.LastPlayedDate
			}
			if !addedAt.IsZero() && (acc.latestAddedAt.IsZero() || addedAt.After(acc.latestAddedAt)) {
				acc.latestAddedAt = addedAt
				acc.entry.LatestAddedDate = addedStr
			}
			if hasAff {
				acc.affSum += aff.Score
				acc.affCount++
				if aff.Score > acc.maxAff {
					acc.maxAff = aff.Score
				}
			}
			acc.movieIDs = append(acc.movieIDs, item.ID)
		}
		if len(seen) > 0 {
			movieSizes[item.ID] = sizeBytes
		}
		return true
	})

	searchLower := strings.ToLower(params.search)
	matched := make([]*actorAcc, 0, len(actors))
	for _, acc := range actors {
		if acc.entry.MovieCount < params.minMovies {
			continue
		}
		if params.excludeFavorites && acc.entry.IsFavorite {
			continue
		}
		if params.excludeFavMovieAct && acc.entry.FavoriteMovieCount > 0 {
			continue
		}
		if searchLower != "" &&
			!strings.Contains(acc.normalizedName, searchLower) &&
			!strings.Contains(strings.ToLower(acc.entry.OriginalName), searchLower) {
			continue
		}
		neverPlayed := acc.entry.PlayCount <= 0 && acc.entry.PlayedMovieCount == 0 && acc.lastPlayedAt.IsZero()
		var refTime time.Time
		if neverPlayed {
			if !params.includeNeverPlayed || acc.latestAddedAt.IsZero() {
				continue
			}
			refTime = acc.latestAddedAt
		} else {
			if acc.lastPlayedAt.IsZero() {
				if acc.latestAddedAt.IsZero() {
					continue
				}
				refTime = acc.latestAddedAt
			} else {
				refTime = acc.lastPlayedAt
			}
		}
		inactiveDays := int(now.Sub(refTime).Hours() / 24)
		if inactiveDays < params.inactiveDays {
			continue
		}
		acc.entry.NeverPlayed = neverPlayed
		acc.entry.InactiveDays = inactiveDays

		affVal := 0.0
		if hasProfile && acc.affCount > 0 {
			meanAff := roundDecimals(acc.affSum/float64(acc.affCount), 4)
			maxAff := roundDecimals(acc.maxAff, 4)
			acc.entry.AffinityScore = &meanAff
			acc.entry.MaxMovieAffinity = &maxAff
			affVal = 0.7*meanAff + 0.3*maxAff
			if params.maxAffinity != nil && meanAff > *params.maxAffinity {
				continue
			}
		} else if hasProfile && params.maxAffinity != nil && 0 > *params.maxAffinity {
			continue
		}
		acc.entry.ColdScore = computeColdScore(inactiveDays, params.inactiveDays, affVal, hasProfile && acc.affCount > 0)
		acc.entry.Reasons = buildStaleActorReasons(acc.entry)
		matched = append(matched, acc)
	}

	sort.SliceStable(matched, func(i, j int) bool {
		left, right := matched[i], matched[j]
		asc := params.order == "asc"
		var cmp int
		switch params.sortBy {
		case "affinity":
			cmp = compareOptionalFloat(left.entry.AffinityScore, right.entry.AffinityScore)
		case "inactive_days":
			cmp = compareInt(left.entry.InactiveDays, right.entry.InactiveDays)
		case "size_bytes":
			cmp = compareInt64(left.entry.TotalSizeBytes, right.entry.TotalSizeBytes)
		case "movie_count":
			cmp = compareInt(left.entry.MovieCount, right.entry.MovieCount)
		case "name":
			cmp = strings.Compare(left.normalizedName, right.normalizedName)
		default:
			cmp = compareFloat(left.entry.ColdScore, right.entry.ColdScore)
		}
		if cmp != 0 {
			if asc {
				return cmp < 0
			}
			return cmp > 0
		}
		if c := compareFloat(left.entry.ColdScore, right.entry.ColdScore); c != 0 {
			return c > 0
		}
		if c := compareInt(left.entry.InactiveDays, right.entry.InactiveDays); c != 0 {
			return c > 0
		}
		return left.entry.ID < right.entry.ID
	})

	summary := staleActorsSummary{
		TotalActors:       len(matched),
		ProfileSeedCount:  len(seeds),
		FavoriteActorSeed: len(favActors),
	}
	uniqueMovies := make(map[string]struct{})
	for _, acc := range matched {
		if acc.entry.NeverPlayed {
			summary.NeverPlayedActors++
		}
		for _, mid := range acc.movieIDs {
			if _, seen := uniqueMovies[mid]; seen {
				continue
			}
			uniqueMovies[mid] = struct{}{}
			summary.TotalMovies++
			summary.ReclaimableBytes += movieSizes[mid]
		}
	}

	total := len(matched)
	pageItems := make([]staleActorEntry, 0)
	hasMore := false
	if params.offset < total {
		end := min(params.offset+params.limit, total)
		pageItems = make([]staleActorEntry, 0, end-params.offset)
		for _, acc := range matched[params.offset:end] {
			pageItems = append(pageItems, acc.entry)
		}
		hasMore = end < total
	}
	respondOK(w, staleActorsResponse{
		UserID:           params.userID,
		LibraryIDs:       params.libraryIDs,
		ProfileSource:    string(params.profileSource),
		EffectiveProfile: effectiveProfile,
		HasProfile:       hasProfile,
		InactiveDays:     params.inactiveDays,
		Sort:             params.sortBy,
		Order:            params.order,
		Total:            total,
		Limit:            params.limit,
		Offset:           params.offset,
		HasMore:          hasMore,
		Summary:          summary,
		Items:            pageItems,
	})
}

func (s *Server) parseStaleParams(r *http.Request, forPeople bool) (staleCommonParams, int) {
	query := r.URL.Query()
	params := staleCommonParams{
		inactiveDays:       defaultStaleInactiveDays,
		includeNeverPlayed: true,
		excludeFavorites:   true,
		excludeFavActors:   false,
		excludeFavMovieAct: true,
		profileSource:      staleProfileFavorites,
		minMovies:          1,
		search:             strings.TrimSpace(query.Get("q")),
		limit:              defaultStaleLimit,
	}
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(query.Get("UserId"))
	}
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	if !s.dashboardUserExists(r, userID) {
		return params, CodeInvalidParam
	}
	params.userID = userID

	libraries := splitCSV(query.Get("library"))
	for _, libID := range libraries {
		if _, ok := s.libraryByID(libID); !ok {
			return params, CodeLibraryNotFound
		}
	}
	params.libraryIDs = libraries

	if raw := strings.TrimSpace(query.Get("inactive_days")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if v < minStaleInactiveDays || v > maxStaleInactiveDays {
			return params, CodeOutOfRange
		}
		params.inactiveDays = v
	}
	if v, code := parseOptionalBoolDefault(query, "include_never_played", true); code != CodeOK {
		return params, code
	} else {
		params.includeNeverPlayed = v
	}
	if v, code := parseOptionalBoolDefault(query, "exclude_favorites", true); code != CodeOK {
		return params, code
	} else {
		params.excludeFavorites = v
	}
	if v, code := parseOptionalBoolDefault(query, "exclude_favorite_actors", false); code != CodeOK {
		return params, code
	} else {
		params.excludeFavActors = v
	}
	if v, code := parseOptionalBoolDefault(query, "exclude_with_favorite_movies", true); code != CodeOK {
		return params, code
	} else {
		params.excludeFavMovieAct = v
	}
	if raw := strings.TrimSpace(query.Get("max_affinity")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return params, CodeInvalidParam
		}
		if v < 0 || v > 1 {
			return params, CodeOutOfRange
		}
		params.maxAffinity = &v
	}
	switch strings.ToLower(strings.TrimSpace(query.Get("profile_source"))) {
	case "", "favorites":
		params.profileSource = staleProfileFavorites
	case "watched":
		params.profileSource = staleProfileWatched
	case "both":
		params.profileSource = staleProfileBoth
	case "auto":
		params.profileSource = staleProfileAuto
	default:
		return params, CodeInvalidParam
	}
	if raw := strings.TrimSpace(query.Get("min_movies")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if v < 1 || v > 10000 {
			return params, CodeOutOfRange
		}
		params.minMovies = v
	}
	limit, code := nativeClampLimit(query.Get("limit"), defaultStaleLimit, 1, maxStaleLimit)
	if code != CodeOK {
		return params, code
	}
	params.limit = limit
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return params, CodeInvalidParam
		}
		if v < 0 {
			return params, CodeOutOfRange
		}
		params.offset = v
	}

	sortBy := strings.ToLower(strings.TrimSpace(query.Get("sort")))
	if sortBy == "" {
		sortBy = "cold_score"
	}
	if forPeople {
		switch sortBy {
		case "cold_score", "affinity", "inactive_days", "size_bytes", "movie_count", "name":
		default:
			return params, CodeInvalidParam
		}
	} else {
		switch sortBy {
		case "cold_score", "affinity", "inactive_days", "size_bytes", "added", "name":
		default:
			return params, CodeInvalidParam
		}
	}
	params.sortBy = sortBy

	order := strings.ToLower(strings.TrimSpace(query.Get("order")))
	switch order {
	case "":
		if sortBy == "affinity" || sortBy == "added" || sortBy == "name" {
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

func parseOptionalBoolDefault(query url.Values, key string, fallback bool) (bool, int) {
	if !query.Has(key) {
		return fallback, CodeOK
	}
	switch strings.ToLower(strings.TrimSpace(query.Get(key))) {
	case "true", "1":
		return true, CodeOK
	case "false", "0":
		return false, CodeOK
	default:
		return fallback, CodeInvalidParam
	}
}

func buildStaleProfileInputs(ix *index.Index, userData map[string]model.UserData, source staleProfileSource) ([]index.RecommendSeed, map[string]struct{}, string) {
	favActors := make(map[string]struct{})
	ix.ForEachPerson(func(person *model.Person) bool {
		if userData[person.ID].IsFavorite {
			favActors[person.ID] = struct{}{}
		}
		return true
	})

	collectSeeds := func(includeFav, includeWatched bool) []index.RecommendSeed {
		type weightedSeed struct {
			id     string
			weight float64
		}
		list := make([]weightedSeed, 0)
		for itemID, ud := range userData {
			useFav := includeFav && ud.IsFavorite
			useWatched := includeWatched && ud.Played
			if !useFav && !useWatched {
				continue
			}
			item, ok := ix.Item(itemID)
			if !ok || item.IsTVContainer() {
				continue
			}
			weight := 0.6
			if useFav {
				weight = 1.0
			}
			if ud.Rating != nil {
				r := *ud.Rating
				if r < 1 {
					r = 1
				}
				if r > 5 {
					r = 5
				}
				weight *= 0.5 + 0.5*(r-1)/4
			}
			list = append(list, weightedSeed{id: itemID, weight: weight})
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].weight != list[j].weight {
				return list[i].weight > list[j].weight
			}
			return list[i].id < list[j].id
		})
		if len(list) > 200 {
			list = list[:200]
		}
		out := make([]index.RecommendSeed, 0, len(list))
		for _, entry := range list {
			out = append(out, index.RecommendSeed{ItemID: entry.id, Weight: entry.weight})
		}
		return out
	}

	switch source {
	case staleProfileWatched:
		return collectSeeds(false, true), nil, string(staleProfileWatched)
	case staleProfileBoth:
		return collectSeeds(true, true), favActors, string(staleProfileBoth)
	case staleProfileAuto:
		seeds := collectSeeds(true, false)
		if len(seeds) > 0 || len(favActors) > 0 {
			return seeds, favActors, string(staleProfileFavorites)
		}
		watched := collectSeeds(false, true)
		if len(watched) > 0 {
			return watched, nil, string(staleProfileWatched)
		}
		return nil, nil, "none"
	default:
		seeds := collectSeeds(true, false)
		if len(seeds) == 0 && len(favActors) == 0 {
			return nil, nil, "none"
		}
		return seeds, favActors, string(staleProfileFavorites)
	}
}

func evaluateMovieStaleness(item model.Item, ud model.UserData, now time.Time, thresholdDays int, includeNeverPlayed bool) (bool, int, string, bool) {
	addedAt, addedStr := resolveItemAddedTime(item)
	playedAt, hasPlayedAt := parseStaleTime(ud.LastPlayedDate)
	neverPlayed := ud.PlayCount <= 0 && !ud.Played && ud.PlaybackPositionTicks <= 0 && !hasPlayedAt
	if neverPlayed {
		if !includeNeverPlayed || addedAt.IsZero() {
			return false, 0, addedStr, false
		}
		days := int(now.Sub(addedAt).Hours() / 24)
		if days < thresholdDays {
			return true, days, addedStr, false
		}
		return true, days, addedStr, true
	}
	ref := playedAt
	if ref.IsZero() {
		ref = addedAt
	}
	if ref.IsZero() {
		return false, 0, addedStr, false
	}
	days := int(now.Sub(ref).Hours() / 24)
	if days < thresholdDays {
		return false, days, addedStr, false
	}
	return false, days, addedStr, true
}

func resolveItemAddedTime(item model.Item) (time.Time, string) {
	if parsed, ok := parseStaleTime(item.DateCreated); ok {
		return parsed, item.DateCreated
	}
	if item.UpdatedAt > 0 {
		t := time.Unix(item.UpdatedAt, 0).UTC()
		return t, t.Format(time.RFC3339)
	}
	return time.Time{}, ""
}

func parseStaleTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func itemHasAnyActor(item model.Item, actorIDs map[string]struct{}) bool {
	if len(actorIDs) == 0 {
		return false
	}
	for _, credit := range item.People {
		if !strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
			continue
		}
		if _, ok := actorIDs[credit.PersonID]; ok {
			return true
		}
	}
	return false
}

func computeColdScore(inactiveDays, thresholdDays int, affinity float64, hasProfile bool) float64 {
	denom := float64(max(thresholdDays*2, 1))
	staleness := float64(inactiveDays) / denom
	if staleness < 0 {
		staleness = 0
	}
	if staleness > 1 {
		staleness = 1
	}
	if !hasProfile {
		return roundDecimals(100.0*staleness, 2)
	}
	if affinity < 0 {
		affinity = 0
	}
	if affinity > 1 {
		affinity = 1
	}
	return roundDecimals(100.0*(0.60*(1.0-affinity)+0.40*staleness), 2)
}

func buildStaleMovieReasons(neverPlayed bool, inactiveDays int, affinityScore *float64, affinity *index.AffinityScore) []string {
	reasons := make([]string, 0, 3)
	if neverPlayed {
		reasons = append(reasons, fmt.Sprintf("入库 %d 天从未观看", inactiveDays))
	} else {
		reasons = append(reasons, fmt.Sprintf("已 %d 天未观看", inactiveDays))
	}
	if affinityScore != nil {
		reasons = append(reasons, fmt.Sprintf("与最爱画像匹配度 %.0f%%", (*affinityScore)*100))
		if affinity != nil && affinity.SeedMatches == 0 {
			reasons = append(reasons, "与最爱影片无重合标签、题材或演员")
		}
	}
	return reasons
}

func buildStaleActorReasons(entry staleActorEntry) []string {
	reasons := make([]string, 0, 3)
	if entry.NeverPlayed {
		reasons = append(reasons, fmt.Sprintf("收录 %d 部影片，已 %d 天从未观看", entry.MovieCount, entry.InactiveDays))
	} else {
		reasons = append(reasons, fmt.Sprintf("收录 %d 部影片，已 %d 天未观看", entry.MovieCount, entry.InactiveDays))
	}
	if entry.AffinityScore != nil {
		reasons = append(reasons, fmt.Sprintf("作品与最爱画像平均匹配度 %.0f%%", (*entry.AffinityScore)*100))
	}
	return reasons
}

func sortStaleMovies(items []staleMovieEntry, sortBy, order string) {
	asc := order == "asc"
	sort.SliceStable(items, func(i, j int) bool {
		left, right := items[i], items[j]
		var cmp int
		switch sortBy {
		case "affinity":
			cmp = compareOptionalFloat(left.AffinityScore, right.AffinityScore)
		case "inactive_days":
			cmp = compareInt(left.InactiveDays, right.InactiveDays)
		case "size_bytes":
			cmp = compareInt64(left.SizeBytes, right.SizeBytes)
		case "added":
			cmp = strings.Compare(left.AddedDate, right.AddedDate)
		case "name":
			cmp = strings.Compare(strings.ToLower(left.Item.Name), strings.ToLower(right.Item.Name))
		default:
			cmp = compareFloat(left.ColdScore, right.ColdScore)
		}
		if cmp != 0 {
			if asc {
				return cmp < 0
			}
			return cmp > 0
		}
		if c := compareFloat(left.ColdScore, right.ColdScore); c != 0 {
			return c > 0
		}
		if c := compareInt(left.InactiveDays, right.InactiveDays); c != 0 {
			return c > 0
		}
		return left.Item.ID < right.Item.ID
	})
}

func compareOptionalFloat(left, right *float64) int {
	if left == nil && right == nil {
		return 0
	}
	if left == nil {
		return -1
	}
	if right == nil {
		return 1
	}
	return compareFloat(*left, *right)
}
