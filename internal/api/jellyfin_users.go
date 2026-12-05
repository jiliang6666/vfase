package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"vfast/internal/userstore"
)

func jellyfinLocalUser(user userstore.User) jellyfinUser {
	return jellyfinUser{ID: user.ID, Name: user.Name, HasPassword: user.HasPassword}
}

func (s *Server) handleJellyfinCreateUser(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	var body struct {
		Name     string `json:"Name"`
		Password string `json:"Password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		jellyfinError(w, http.StatusBadRequest, "invalid user body")
		return
	}
	user, err := s.users.CreateUser(r.Context(), body.Name, body.Password)
	switch {
	case errors.Is(err, userstore.ErrInvalidUser):
		jellyfinError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, userstore.ErrUserExists):
		jellyfinError(w, http.StatusConflict, err.Error())
	case err != nil:
		jellyfinError(w, http.StatusInternalServerError, "failed to create user")
	default:
		jellyfinWriteJSON(w, http.StatusOK, jellyfinLocalUser(user))
	}
}
