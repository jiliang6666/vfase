package userstore

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLocalUserPasswordAndToken(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	for _, fields := range [][2]string{{"", "password"}, {"user", " "}} {
		if _, err := store.CreateUser(ctx, fields[0], fields[1]); !errors.Is(err, ErrInvalidUser) {
			t.Fatalf("CreateUser with empty field = %v", err)
		}
	}
	user, err := store.CreateUser(ctx, " Other ", "example password")
	if err != nil || user.Name != "Other" || !user.HasPassword || user.ID == DefaultUserID || len(user.ID) != 32 {
		t.Fatalf("CreateUser = %+v, %v", user, err)
	}
	var stored string
	if err := store.db.QueryRowContext(ctx, `SELECT password FROM vfast_users WHERE id = ?`, user.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, localPasswordPrefix) || strings.Contains(stored, "example password") {
		t.Fatal("password must be stored as a salted hash")
	}
	if _, err := store.CreateUser(ctx, "OTHER", "different password"); !errors.Is(err, ErrUserExists) {
		t.Fatalf("CreateUser case-insensitive duplicate = %v", err)
	}
	if _, err := store.Authenticate(ctx, "other", "wrong password"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Authenticate with wrong password = %v", err)
	}
	if loggedIn, err := store.Authenticate(ctx, "OTHER", "example password"); err != nil || loggedIn.ID != user.ID {
		t.Fatalf("Authenticate = %+v, %v", loggedIn, err)
	}
	token, err := store.IssueToken(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tokenUser, err := store.ValidateToken(ctx, token); err != nil || tokenUser.ID != user.ID {
		t.Fatalf("ValidateToken = %+v, %v", tokenUser, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE vfast_users SET disabled = 1 WHERE id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authenticate(ctx, "Other", "example password"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Authenticate disabled = %v", err)
	}
	if _, err := store.ValidateToken(ctx, token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ValidateToken disabled = %v", err)
	}
	if _, err := store.IssueToken(ctx, user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("IssueToken disabled = %v", err)
	}
}

func TestLocalUserStorageFailures(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	malformed := localPasswordPrefix + "not-a-hash"
	if _, err := store.db.ExecContext(ctx, `UPDATE vfast_users SET password = ? WHERE id = ?`, malformed, DefaultUserID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authenticate(ctx, DefaultUserName, malformed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Authenticate with malformed stored hash = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Authenticate(ctx, DefaultUserName, "password"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Authenticate with closed database = %v", err)
	}
	if _, err := store.CreateUser(ctx, "Other", "password"); err == nil || errors.Is(err, ErrUserExists) {
		t.Fatalf("CreateUser with closed database = %v", err)
	}
}

func TestPlaybackSessionCollisionBetweenLocalUsers(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	other, err := store.CreateUser(ctx, "Other", "password")
	if err != nil {
		t.Fatal(err)
	}
	session := Session{PlaySessionID: "shared", UserID: DefaultUserID, ItemID: "item"}
	if err := store.StartSession(ctx, session, nil); err != nil {
		t.Fatal(err)
	}
	foreign := session
	foreign.UserID = other.ID
	position := int64(100)
	if err := store.StartSession(ctx, foreign, &position); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign StartSession = %v", err)
	}
	if err := store.UpdateUserSession(ctx, other.ID, session.PlaySessionID, SessionProgress{PositionTicks: &position}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign UpdateUserSession = %v", err)
	}
	if err := store.StopUserSession(ctx, other.ID, session.PlaySessionID, &position); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign StopUserSession = %v", err)
	}
	if got, err := store.Session(ctx, session.PlaySessionID); err != nil || got.UserID != DefaultUserID || got.PositionTicks != 0 {
		t.Fatalf("session after foreign operations = %+v, %v", got, err)
	}
}
