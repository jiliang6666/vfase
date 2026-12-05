package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/tokenstore"
	"vfast/internal/userstore"
)

type jellyfinCredential struct {
	level  accessLevel
	userID string
}

func (s *Server) jellyfinCredential(r *http.Request) (jellyfinCredential, authOutcome) {
	token := strings.TrimSpace(r.Header.Get("X-Emby-Token"))
	if token == "" {
		token = bearerToken(r)
	}
	if token == "" {
		token = r.URL.Query().Get("api_key")
	}
	if token == "" {
		return jellyfinCredential{}, authMissing
	}
	if secureEqual(token, s.cfg.Tokens.Admin) {
		return jellyfinCredential{level: accessAdmin}, authOK
	}
	if secureEqual(token, s.cfg.Tokens.Read) {
		return jellyfinCredential{level: accessRead}, authOK
	}
	if s.tokens != nil {
		if role, ok := s.tokens.Authenticate(token); ok {
			switch role {
			case tokenstore.RoleAdmin:
				return jellyfinCredential{level: accessAdmin}, authOK
			case tokenstore.RoleWrite:
				return jellyfinCredential{level: accessWrite}, authOK
			case tokenstore.RoleRead:
				return jellyfinCredential{level: accessRead}, authOK
			}
		}
	}
	if s.users != nil {
		if user, err := s.users.ValidateToken(r.Context(), token); err == nil {
			return jellyfinCredential{level: accessUser, userID: user.ID}, authOK
		}
	}
	return jellyfinCredential{}, authInvalid
}

func (s *Server) requireJellyfin(level accessLevel, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		credential, outcome := s.jellyfinCredential(r)
		switch outcome {
		case authMissing:
			jellyfinError(w, http.StatusUnauthorized, "missing access token")
			return
		case authInvalid:
			jellyfinError(w, http.StatusUnauthorized, "invalid access token")
			return
		}
		if credential.level < level {
			jellyfinError(w, http.StatusForbidden, "access denied")
			return
		}
		handler(w, r)
	}
}

func (s *Server) jellyfinRoute(mux *http.ServeMux, pattern string, level accessLevel, handler http.HandlerFunc) {
	mux.HandleFunc(pattern, s.requireJellyfin(level, handler))
}

func (s *Server) registerJellyfinRoutes(mux *http.ServeMux) {
	s.jellyfinRoute(mux, "GET /System/Info", accessRead, s.handleJellyfinSystemInfo)
	s.jellyfinRoute(mux, "GET /System/Configuration", accessRead, s.handleJellyfinSystemConfiguration)
	s.jellyfinRoute(mux, "GET /Users", accessRead, s.handleJellyfinUsers)
	s.jellyfinRoute(mux, "GET /Users/Me", accessUser, s.handleJellyfinUsersMe)
	s.jellyfinRoute(mux, "POST /Users/New", accessAdmin, s.handleJellyfinCreateUser)
	s.jellyfinRoute(mux, "POST /Users/AuthenticateByName", accessWrite, s.handleJellyfinAuthenticate)

	s.jellyfinRoute(mux, "GET /UserViews", accessRead, s.handleJellyfinViews)
	s.jellyfinRoute(mux, "GET /Users/{userId}/Views", accessRead, s.handleJellyfinViews)
	s.jellyfinRoute(mux, "GET /Library/MediaFolders", accessRead, s.handleJellyfinViews)
	s.jellyfinRoute(mux, "GET /UserItems/Resume", accessRead, s.handleJellyfinResume)
	s.jellyfinRoute(mux, "GET /Users/{userId}/Items/Resume", accessRead, s.handleJellyfinResume)

	s.jellyfinRoute(mux, "GET /Items", accessRead, s.handleJellyfinItems)
	s.jellyfinRoute(mux, "GET /Users/{userId}/Items", accessRead, s.handleJellyfinItems)
	s.jellyfinRoute(mux, "GET /Items/Latest", accessRead, s.handleJellyfinLatest)
	s.jellyfinRoute(mux, "GET /Users/{userId}/Items/Latest", accessRead, s.handleJellyfinLatest)
	s.jellyfinRoute(mux, "GET /Shows/{seriesId}/Seasons", accessRead, s.handleJellyfinSeasons)
	s.jellyfinRoute(mux, "GET /Shows/{seriesId}/Episodes", accessRead, s.handleJellyfinEpisodes)
	s.jellyfinRoute(mux, "GET /Items/Filters", accessRead, s.handleJellyfinFilters)
	s.jellyfinRoute(mux, "GET /Items/{id}", accessRead, s.handleJellyfinItem)
	s.jellyfinRoute(mux, "GET /Users/{userId}/Items/{id}", accessRead, s.handleJellyfinItem)
	s.jellyfinRoute(mux, "GET /Items/{id}/Similar", accessRead, s.handleJellyfinSimilar)
	s.jellyfinRoute(mux, "GET /Items/{id}/Ancestors", accessRead, s.handleJellyfinAncestors)
	s.jellyfinRoute(mux, "GET /Items/{id}/Images/{type}", accessRead, s.handleJellyfinItemImage)
	s.jellyfinRoute(mux, "GET /Items/{id}/Images/{type}/{index}", accessRead, s.handleJellyfinItemImage)
	s.jellyfinRoute(mux, "POST /Items/{id}/Images/{type}/{index}", accessWrite, s.handleJellyfinImageUpload)
	s.jellyfinRoute(mux, "POST /Items/{id}", accessWrite, s.handleJellyfinUpdateItem)
	s.jellyfinRoute(mux, "DELETE /Items/{id}", accessWrite, s.handleJellyfinDeleteItem)

	s.jellyfinRoute(mux, "GET /Persons", accessRead, s.handleJellyfinPersons)
	s.jellyfinRoute(mux, "GET /Persons/{name}", accessRead, s.handleJellyfinPerson)
	s.jellyfinRoute(mux, "GET /Persons/{name}/Images/{type}", accessRead, s.handleJellyfinPersonImage)
	s.jellyfinRoute(mux, "GET /Studios", accessRead, s.handleJellyfinStudios)

	s.jellyfinRoute(mux, "GET /UserItems/{itemId}/UserData", accessRead, s.handleJellyfinUserDataGet)
	s.jellyfinRoute(mux, "POST /UserItems/{itemId}/UserData", accessUser, s.handleJellyfinUserDataPost)
	for _, path := range []string{
		"POST /UserFavoriteItems/{id}", "DELETE /UserFavoriteItems/{id}",
		"POST /Users/{userId}/FavoriteItems/{id}", "DELETE /Users/{userId}/FavoriteItems/{id}",
	} {
		s.jellyfinRoute(mux, path, accessUser, s.handleJellyfinFavorite)
	}
	for _, path := range []string{
		"POST /UserPlayedItems/{id}", "DELETE /UserPlayedItems/{id}",
		"POST /Users/{userId}/PlayedItems/{id}", "DELETE /Users/{userId}/PlayedItems/{id}",
	} {
		s.jellyfinRoute(mux, path, accessUser, s.handleJellyfinPlayed)
	}

	s.jellyfinRoute(mux, "POST /Items/{id}/PlaybackInfo", accessUser, s.handleJellyfinPlaybackInfo)
	s.jellyfinRoute(mux, "GET /Videos/{id}/stream", accessRead, s.handleJellyfinStream)
	s.jellyfinRoute(mux, "GET /Videos/{id}/master.m3u8", accessRead, s.handleJellyfinMasterPlaylist)
	s.jellyfinRoute(mux, "GET /Videos/{id}/hls/{sessionId}/{file}", accessRead, s.handleJellyfinHLSFile)
	s.jellyfinRoute(mux, "GET /Videos/{id}/{sourceId}/Subtitles/{index}/Stream.vtt", accessRead, s.handleJellyfinSubtitleVTT)
	s.jellyfinRoute(mux, "GET /Videos/{id}/{sourceId}/Subtitles/{index}/Stream.sup", accessRead, s.handleJellyfinSubtitleSUP)
	s.jellyfinRoute(mux, "GET /Videos/{id}/{sourceId}/Subtitles/{index}/subtitles.m3u8", accessRead, s.handleJellyfinSubtitlePlaylist)
	s.jellyfinRoute(mux, "POST /Sessions/Playing", accessUser, s.handleJellyfinSessionStart)
	s.jellyfinRoute(mux, "POST /Sessions/Playing/Progress", accessUser, s.handleJellyfinSessionProgress)
	s.jellyfinRoute(mux, "POST /Sessions/Playing/Stopped", accessUser, s.handleJellyfinSessionStopped)
	s.jellyfinRoute(mux, "POST /Sessions/Playing/Ping", accessUser, s.handleJellyfinSessionPing)
	s.jellyfinRoute(mux, "GET /Sessions", accessRead, s.handleJellyfinSessions)
	s.jellyfinRoute(mux, "DELETE /Videos/ActiveEncodings", accessUser, s.handleJellyfinStopEncoding)

	s.jellyfinRoute(mux, "GET /ScheduledTasks", accessRead, s.handleJellyfinScheduledTasks)
	s.jellyfinRoute(mux, "GET /ScheduledTasks/{id}", accessRead, s.handleJellyfinScheduledTask)
	s.jellyfinRoute(mux, "POST /ScheduledTasks/Running/{id}", accessWrite, s.handleJellyfinRunScheduledTask)
}

func (s *Server) handleJellyfinSystemInfo(w http.ResponseWriter, r *http.Request) {
	stats := 0
	if ix := s.currentIndex(); ix != nil {
		stats = ix.Stats().Items
	}
	jellyfinWriteJSON(w, http.StatusOK, map[string]any{
		"ServerName":             "vfast",
		"Version":                jellyfinVersion,
		"Id":                     "2b4d13a8b8174ba2af8cd38d4adc5f6c",
		"OperatingSystem":        "Linux",
		"SystemUpdateLevel":      "Release",
		"HasPendingRestart":      false,
		"SupportsLibraryMonitor": true,
		"LibraryCount":           len(s.currentLibraries()),
		"ItemCount":              stats,
	})
}

func (s *Server) handleJellyfinSystemConfiguration(w http.ResponseWriter, r *http.Request) {
	jellyfinWriteJSON(w, http.StatusOK, map[string]any{
		"MinResumePct":             5,
		"MaxResumePct":             90,
		"MinResumeDurationSeconds": 300,
	})
}

func (s *Server) handleJellyfinUsers(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	credential, _ := s.jellyfinCredential(r)
	out := make([]jellyfinUser, 0)
	if credential.level < accessWrite {
		userID := credential.userID
		if userID == "" {
			userID = userstore.DefaultUserID
		}
		user, err := s.users.User(r.Context(), userID)
		if err == nil {
			out = append(out, jellyfinLocalUser(user))
		} else if !errors.Is(err, userstore.ErrNotFound) {
			jellyfinError(w, http.StatusInternalServerError, "failed to list users")
			return
		}
		jellyfinWriteJSON(w, http.StatusOK, out)
		return
	}
	users, err := s.users.Users(r.Context())
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to list users")
		return
	}
	seen := make(map[string]bool, len(users))
	for _, user := range users {
		out = append(out, jellyfinLocalUser(user))
		seen[user.ID] = true
	}
	imported, err := s.users.HistoryUsers(r.Context())
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to list imported users")
		return
	}
	for _, user := range imported {
		if !seen[user.ID] {
			out = append(out, jellyfinUser{ID: user.ID, Name: user.Name,
				LastLoginDate: user.LastLoginDate, LastActivityDate: user.LastActivityDate})
		}
	}
	jellyfinWriteJSON(w, http.StatusOK, out)
}

func (s *Server) handleJellyfinUsersMe(w http.ResponseWriter, r *http.Request) {
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinLocalUser(user))
}

func (s *Server) handleJellyfinAuthenticate(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > 1<<20 {
		jellyfinError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	var body struct {
		Username string `json:"Username"`
		Pw       string `json:"Pw"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		jellyfinError(w, http.StatusBadRequest, "invalid authentication body")
		return
	}
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	user, err := s.users.Authenticate(r.Context(), body.Username, body.Pw)
	if err != nil {
		jellyfinError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	token, err := s.users.IssueToken(r.Context(), user.ID)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to issue access token")
		return
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinAuthResult{
		User:        jellyfinLocalUser(user),
		AccessToken: token,
		ServerID:    "2b4d13a8b8174ba2af8cd38d4adc5f6c",
	})
}

func (s *Server) jellyfinUserForRequest(r *http.Request, explicit string) (userstore.User, bool) {
	if s.users == nil {
		return userstore.User{}, false
	}
	for _, id := range []string{r.PathValue("userId"), r.URL.Query().Get("UserId")} {
		if id == "" {
			continue
		}
		if explicit != "" && explicit != id {
			return userstore.User{}, false
		}
		explicit = id
	}
	credential, _ := s.jellyfinCredential(r)
	if credential.userID != "" {
		if explicit != "" && explicit != credential.userID {
			return userstore.User{}, false
		}
		explicit = credential.userID
	}
	if explicit == "" {
		explicit = userstore.DefaultUserID
	}
	if credential.level < accessUser && explicit != userstore.DefaultUserID {
		return userstore.User{}, false
	}
	user, err := s.users.User(r.Context(), explicit)
	if errors.Is(err, userstore.ErrNotFound) && credential.level >= accessWrite {
		user, err = s.users.HistoryUser(r.Context(), explicit)
	}
	return user, err == nil
}

func (s *Server) handleJellyfinViews(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("userId") != "" || r.URL.Query().Get("UserId") != "" {
		if _, ok := s.jellyfinUserForRequest(r, ""); !ok {
			jellyfinError(w, http.StatusUnauthorized, "unknown user")
			return
		}
	}
	items := make([]jellyfinItem, 0, len(s.currentLibraries()))
	for _, library := range s.currentLibraries() {
		if !library.IsEnabled() {
			continue
		}
		items = append(items, s.jellyfinLibraryItem(library))
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: items, TotalRecordCount: len(items)})
}

func (s *Server) handleJellyfinResume(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	limit := queryInt(r, "Limit", 12)
	responseLimit := limit
	if responseLimit <= 0 {
		responseLimit = 112
	}
	if responseLimit > 500 {
		responseLimit = 500
	}
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	parent, _ := s.publicLibrary(r.URL.Query().Get("ParentId"))
	items := make([]jellyfinItem, 0, responseLimit)
	total := 0
	err := s.users.VisitResume(r.Context(), user.ID, func(data model.UserData) (bool, error) {
		item, exists := ix.Item(data.ItemID)
		if !exists || (parent != "" && item.LibraryID != parent) {
			return true, nil
		}
		if value := r.URL.Query().Get("IncludeItemTypes"); value != "" && !containsFold(splitCSV(value), item.Type) {
			return true, nil
		}
		total++
		if len(items) < responseLimit {
			dto := s.jellyfinItem(item, user.ID, map[string]model.UserData{item.ID: data})
			items = append(items, dto)
		}
		return true, nil
	})
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to load resume list")
		return
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: items, TotalRecordCount: total})
}

func queryInt(r *http.Request, key string, fallback int) int {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return fallback
	}
	var number int
	if _, err := fmt.Sscanf(value, "%d", &number); err != nil {
		return fallback
	}
	return number
}

func (s *Server) handleJellyfinFilters(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	parent, _ := s.publicLibrary(r.URL.Query().Get("ParentId"))
	genres := make([]string, 0)
	tags := make([]string, 0)
	years := make([]int, 0)
	seenGenres := make(map[string]struct{})
	seenTags := make(map[string]struct{})
	seenYears := make(map[int]struct{})
	includeTypes := splitCSV(r.URL.Query().Get("IncludeItemTypes"))
	itemQuery := index.Query{Types: includeTypes}
	if parent != "" {
		itemQuery.LibraryIDs = []string{parent}
	}
	ix.ForEachMatch(itemQuery, func(item *model.Item) bool {
		if parent != "" && item.LibraryID != parent {
			return true
		}
		if len(includeTypes) > 0 && !containsFold(includeTypes, item.Type) {
			return true
		}
		for _, genre := range item.Genres {
			if _, ok := seenGenres[genre]; !ok {
				seenGenres[genre] = struct{}{}
				genres = append(genres, genre)
			}
		}
		for _, tag := range item.Tags {
			if _, ok := seenTags[tag]; !ok {
				seenTags[tag] = struct{}{}
				tags = append(tags, tag)
			}
		}
		if item.ProductionYear > 0 {
			if _, ok := seenYears[item.ProductionYear]; !ok {
				seenYears[item.ProductionYear] = struct{}{}
				years = append(years, item.ProductionYear)
			}
		}
		return true
	})
	jellyfinWriteJSON(w, http.StatusOK, jellyfinFilterOptions{Genres: genres, Tags: tags, Years: years})
}

func (s *Server) handleJellyfinStudios(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	parent, _ := s.publicLibrary(r.URL.Query().Get("ParentId"))
	var items []jellyfinStudio
	if parent != "" {
		seen := make(map[string]struct{})
		ix.ForEachMatch(index.Query{LibraryIDs: []string{parent}}, func(item *model.Item) bool {
			if item.LibraryID != parent {
				return true
			}
			for _, studio := range item.Studios {
				if _, ok := seen[studio]; ok {
					continue
				}
				seen[studio] = struct{}{}
				items = append(items, jellyfinStudio{Name: studio, ID: userstore.PublicStudioID(studio)})
			}
			return true
		})
	} else {
		values := ix.Values("studios")
		items = make([]jellyfinStudio, 0, len(values))
		for _, value := range values {
			items = append(items, jellyfinStudio{Name: value.Value, ID: userstore.PublicStudioID(value.Value)})
		}
	}
	start := queryInt(r, "StartIndex", 0)
	limit := queryInt(r, "Limit", len(items))
	page, total := paginate(items, start, limit)
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPageStudio{Items: page, TotalRecordCount: total})
}

type jellyfinItemPageStudio struct {
	Items            []jellyfinStudio `json:"Items"`
	TotalRecordCount int              `json:"TotalRecordCount"`
}

func (s *Server) handleJellyfinPersons(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	user, _ := s.jellyfinUserForRequest(r, "")
	userData, _ := s.jellyfinUserDataMap(r, user.ID)
	search := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("SearchTerm")))
	favorites := queryBool(r, "IsFavorite", false)
	items := make([]jellyfinItem, 0)
	ix.ForEachPerson(func(ptr *model.Person) bool {
		person := *ptr
		if search != "" && !strings.Contains(strings.ToLower(person.Name+" "+person.OriginalName), search) {
			return true
		}
		dto := s.jellyfinPersonItem(person, user.ID, userData)
		if favorites && (dto.UserData == nil || !dto.UserData.IsFavorite) {
			return true
		}
		items = append(items, dto)
		return true
	})
	start := queryInt(r, "StartIndex", 0)
	limit := queryInt(r, "Limit", len(items))
	page, total := paginate(items, start, limit)
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: page, TotalRecordCount: total})
}

func (s *Server) handleJellyfinPerson(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	user, _ := s.jellyfinUserForRequest(r, "")
	userData, _ := s.jellyfinUserDataMap(r, user.ID)
	var matched model.Person
	found := false
	ix.ForEachPerson(func(person *model.Person) bool {
		if strings.EqualFold(person.Name, name) || person.ID == name {
			matched = *person
			found = true
			return false
		}
		return true
	})
	if found {
		jellyfinWriteJSON(w, http.StatusOK, s.jellyfinPersonItem(matched, user.ID, userData))
		return
	}
	jellyfinError(w, http.StatusNotFound, "person not found")
}

func queryBool(r *http.Request, key string, fallback bool) bool {
	value := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	switch value {
	case "true", "1":
		return true
	case "false", "0":
		return false
	default:
		return fallback
	}
}
