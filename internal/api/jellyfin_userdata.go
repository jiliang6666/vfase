package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"vfast/internal/model"
)

func (s *Server) jellyfinItemExists(id string) bool {
	ix := s.currentIndex()
	if ix == nil {
		return false
	}
	if _, ok := ix.Item(id); ok {
		return true
	}
	_, ok := ix.Person(id)
	return ok
}

func (s *Server) handleJellyfinUserDataGet(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	itemID := r.PathValue("itemId")
	if !s.jellyfinItemExists(itemID) {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	value, err := s.users.UserData(r.Context(), user.ID, itemID)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to read user data")
		return
	}
	s.publishUserDataChanged(user.ID, itemID, value)
	jellyfinWriteJSON(w, http.StatusOK, jellyfinUserDataFromModel(value))
}

func (s *Server) handleJellyfinUserDataPost(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	itemID := r.PathValue("itemId")
	if !s.jellyfinItemExists(itemID) {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	var body struct {
		UserID                string  `json:"UserId"`
		PlaybackPositionTicks *int64  `json:"PlaybackPositionTicks"`
		IsFavorite            *bool   `json:"IsFavorite"`
		Played                *bool   `json:"Played"`
		LastPlayedDate        *string `json:"LastPlayedDate"`
		PlayCount             *int    `json:"PlayCount"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		jellyfinError(w, http.StatusBadRequest, "invalid user data body")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, body.UserID)
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	patch := model.UserData{}
	hasPosition := body.PlaybackPositionTicks != nil
	if hasPosition {
		patch.PlaybackPositionTicks = *body.PlaybackPositionTicks
	}
	hasPlayed := body.Played != nil
	if hasPlayed {
		patch.Played = *body.Played
	}
	hasFavorite := body.IsFavorite != nil
	if hasFavorite {
		patch.IsFavorite = *body.IsFavorite
	}
	hasPlayCount := body.PlayCount != nil
	if hasPlayCount {
		patch.PlayCount = *body.PlayCount
		if patch.PlayCount < 0 {
			jellyfinError(w, http.StatusBadRequest, "PlayCount must not be negative")
			return
		}
	}
	if body.LastPlayedDate != nil {
		patch.LastPlayedDate = strings.TrimSpace(*body.LastPlayedDate)
	}
	value, err := s.users.PutUserDataPatch(r.Context(), user.ID, itemID, patch,
		hasPosition, hasPlayed, hasFavorite, hasPlayCount)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to save user data")
		return
	}
	s.publishUserDataChanged(user.ID, itemID, value)
	jellyfinWriteJSON(w, http.StatusOK, jellyfinUserDataFromModel(value))
}

func (s *Server) handleJellyfinFavorite(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	itemID := r.PathValue("id")
	if !s.jellyfinItemExists(itemID) {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	favorite := r.Method == http.MethodPost
	if err := s.users.SetFavorite(r.Context(), user.ID, itemID, favorite); err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to update favorite")
		return
	}
	value, err := s.users.UserData(r.Context(), user.ID, itemID)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to read user data")
		return
	}
	s.publishUserDataChanged(user.ID, itemID, value)
	jellyfinWriteJSON(w, http.StatusOK, jellyfinUserDataFromModel(value))
}

func (s *Server) handleJellyfinPlayed(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	itemID := r.PathValue("id")
	if !s.jellyfinItemExists(itemID) {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	played := r.Method == http.MethodPost
	value, err := s.users.SetPlayed(r.Context(), user.ID, itemID, played)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to update played state")
		return
	}
	s.publishUserDataChanged(user.ID, itemID, value)
	jellyfinWriteJSON(w, http.StatusOK, jellyfinUserDataFromModel(value))
}
