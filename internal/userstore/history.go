package userstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"vfast/internal/model"
)

type HistoryUser struct {
	ID               string
	Name             string
	LastLoginDate    string
	LastActivityDate string
}

type HistoryImport struct {
	User  HistoryUser
	Items []model.UserData
}

type HistorySelection uint8

const (
	HistoryProfile HistorySelection = 1 << iota
	HistoryPlayed
	HistoryProgress
	HistoryPlayCount
	HistoryLastPlayed
	HistoryFavorite
	HistoryPeopleProfiles
	HistoryAll = HistoryProfile | HistoryPlayed | HistoryProgress | HistoryPlayCount | HistoryLastPlayed | HistoryFavorite | HistoryPeopleProfiles
)

func (selection HistorySelection) IncludesItems() bool {
	return selection&(HistoryPlayed|HistoryProgress|HistoryPlayCount|HistoryLastPlayed|HistoryFavorite) != 0
}

func (selection HistorySelection) HasItemData(value model.UserData) bool {
	return selection&HistoryPlayed != 0 && value.Played ||
		selection&HistoryProgress != 0 && value.PlaybackPositionTicks != 0 ||
		selection&HistoryPlayCount != 0 && value.PlayCount != 0 ||
		selection&HistoryLastPlayed != 0 && value.LastPlayedDate != "" ||
		selection&HistoryFavorite != 0 && value.IsFavorite
}

type HistoryChanges struct {
	Written   int `json:"written"`
	Unchanged int `json:"unchanged"`
	Preserved int `json:"preserved"`
}

func (s *Store) HistoryUsers(ctx context.Context) ([]HistoryUser, error) {
	rows, err := s.reader().QueryContext(ctx, `
SELECT id, name, last_login_date, last_activity_date FROM jellyfin_history_users ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []HistoryUser
	for rows.Next() {
		var user HistoryUser
		if err := rows.Scan(&user.ID, &user.Name, &user.LastLoginDate, &user.LastActivityDate); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

func (s *Store) HistoryUser(ctx context.Context, id string) (User, error) {
	user := User{ID: id}
	err := s.reader().QueryRowContext(ctx, `SELECT name FROM jellyfin_history_users WHERE id = ?`, id).Scan(&user.Name)
	return user, err
}

func (s *Store) ImportHistory(ctx context.Context, imports []HistoryImport, selection HistorySelection) (HistoryChanges, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return HistoryChanges{}, err
	}
	defer tx.Rollback()
	var changes HistoryChanges
	for _, entry := range imports {
		written := changes.Written
		if selection.IncludesItems() {
			for _, value := range entry.Items {
				value.UserID = entry.User.ID
				if err := importHistoryItem(ctx, tx, value, selection, &changes); err != nil {
					return HistoryChanges{}, err
				}
			}
		}
		includeProfile := selection&HistoryProfile != 0
		if !includeProfile && changes.Written == written {
			continue
		}
		user := entry.User
		if !includeProfile {
			user.LastLoginDate, user.LastActivityDate = "", ""
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_history_users(id, name, last_login_date, last_activity_date) VALUES(?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, last_login_date=excluded.last_login_date,
  last_activity_date=excluded.last_activity_date WHERE ?`,
			user.ID, user.Name, user.LastLoginDate, user.LastActivityDate, includeProfile); err != nil {
			return HistoryChanges{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return HistoryChanges{}, err
	}
	if changes.Written > 0 {
		for _, entry := range imports {
			s.dataCache.invalidateUser(entry.User.ID)
		}
	}
	return changes, nil
}

func importHistoryItem(ctx context.Context, tx *sql.Tx, incoming model.UserData, selection HistorySelection, changes *HistoryChanges) error {
	local, err := readUserData(ctx, tx, incoming.UserID, incoming.ItemID)
	if err != nil {
		return err
	}
	exists := local.UpdatedAt != 0
	baseline := model.UserData{UserID: incoming.UserID, ItemID: incoming.ItemID}
	canCompare := !exists
	if exists {
		var snapshot string
		err := tx.QueryRowContext(ctx, `SELECT snapshot FROM jellyfin_history_baselines WHERE user_id=? AND item_id=?`,
			local.UserID, local.ItemID).Scan(&snapshot)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if err := json.Unmarshal([]byte(snapshot), &baseline); err != nil {
				return err
			}
			canCompare = true
		}
	}
	merged := local
	preserved := false
	if selection&HistoryPlayed != 0 {
		mergeHistoryField(&merged.Played, &baseline.Played, incoming.Played, canCompare, &preserved)
	}
	if selection&HistoryProgress != 0 {
		mergeHistoryField(&merged.PlaybackPositionTicks, &baseline.PlaybackPositionTicks, incoming.PlaybackPositionTicks, canCompare, &preserved)
	}
	if selection&HistoryPlayCount != 0 {
		mergeHistoryField(&merged.PlayCount, &baseline.PlayCount, incoming.PlayCount, canCompare, &preserved)
	}
	if selection&HistoryLastPlayed != 0 {
		mergeHistoryField(&merged.LastPlayedDate, &baseline.LastPlayedDate, incoming.LastPlayedDate, canCompare, &preserved)
	}
	if selection&HistoryFavorite != 0 {
		mergeHistoryField(&merged.IsFavorite, &baseline.IsFavorite, incoming.IsFavorite, canCompare, &preserved)
	}
	if preserved {
		changes.Preserved++
	}
	if merged == local {
		if exists && !preserved {
			changes.Unchanged++
		}
		return nil
	}
	snapshot, err := json.Marshal(baseline)
	if err != nil {
		return err
	}
	merged.UpdatedAt = 0
	if playedAt, err := time.Parse(time.RFC3339Nano, merged.LastPlayedDate); err == nil {
		merged.UpdatedAt = playedAt.Unix()
	}
	if err := putUserData(ctx, tx, merged); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_history_baselines(user_id, item_id, snapshot) VALUES(?,?,?)
ON CONFLICT(user_id, item_id) DO UPDATE SET snapshot=excluded.snapshot`,
		incoming.UserID, incoming.ItemID, string(snapshot)); err != nil {
		return err
	}
	changes.Written++
	return nil
}

func mergeHistoryField[T comparable](local, baseline *T, incoming T, canCompare bool, preserved *bool) {
	if *local == incoming {
		return
	}
	if !canCompare || *local != *baseline {
		*preserved = true
		return
	}
	*local, *baseline = incoming, incoming
}
