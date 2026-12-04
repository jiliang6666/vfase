package api

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

func execUserStoreSQL(t *testing.T, env *testEnv, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(env.srv.cfg.DataDir, "users.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func TestJellyfinResumeFiltersLimitsAndFailures(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	ix := env.srv.currentIndex()
	items := ix.AllItems()
	if len(items) == 0 {
		t.Fatal("scan produced no items")
	}
	item := items[0]
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: item.ID, PlaybackPositionTicks: 10,
	}); err != nil {
		t.Fatal(err)
	}
	base := env.server.URL + "/UserItems/Resume?UserId=" + userstore.DefaultUserID

	resp, raw := jellyfinRequest(t, http.MethodGet, base+"&Limit=0", "read-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume limit 0 status = %d, body=%s", resp.StatusCode, raw)
	}
	page := decodeJSON[jellyfinItemPage](t, raw)
	if page.TotalRecordCount != 1 || len(page.Items) != 1 || page.Items[0].ID != item.ID {
		t.Fatalf("resume limit 0 page = %+v", page)
	}

	resp, raw = jellyfinRequest(t, http.MethodGet, base+"&Limit=1000", "read-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume limit 1000 status = %d, body=%s", resp.StatusCode, raw)
	}
	page = decodeJSON[jellyfinItemPage](t, raw)
	if page.TotalRecordCount != 1 || len(page.Items) != 1 {
		t.Fatalf("resume limit 1000 page = %+v", page)
	}

	resp, raw = jellyfinRequest(t, http.MethodGet, base+"&IncludeItemTypes=Episode", "read-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume filter status = %d, body=%s", resp.StatusCode, raw)
	}
	page = decodeJSON[jellyfinItemPage](t, raw)
	if page.TotalRecordCount != 0 || len(page.Items) != 0 {
		t.Fatalf("resume type filter page = %+v", page)
	}

	resp, raw = jellyfinRequest(t, http.MethodGet,
		base+"&ParentId="+userstore.PublicLibraryID("lib"), "read-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resume parent status = %d, body=%s", resp.StatusCode, raw)
	}
	page = decodeJSON[jellyfinItemPage](t, raw)
	if page.TotalRecordCount != 1 || len(page.Items) != 1 {
		t.Fatalf("resume parent page = %+v", page)
	}

	resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+"/UserItems/Resume?UserId=missing", "read-token", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resume unknown user status = %d", resp.StatusCode)
	}

	env.srv.index.Store(nil)
	resp, _ = jellyfinRequest(t, http.MethodGet, base, "read-token", "")
	env.srv.index.Store(ix)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("resume without index status = %d", resp.StatusCode)
	}

	execUserStoreSQL(t, env, `DROP TABLE jellyfin_user_data`)
	resp, _ = jellyfinRequest(t, http.MethodGet, base, "read-token", "")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("resume storage failure status = %d", resp.StatusCode)
	}
}

func TestJellyfinAuthenticateRejectsOversizedBody(t *testing.T) {
	env := newTestEnv(t)
	resp, raw := jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Users/AuthenticateByName", "admin-token", strings.Repeat(" ", (1<<20)+1))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized auth status = %d, body=%s", resp.StatusCode, raw)
	}
}

func TestJellyfinUsersReportsHistoryFailure(t *testing.T) {
	env := newTestEnv(t)
	execUserStoreSQL(t, env, `DROP TABLE jellyfin_history_users`)
	resp, raw := jellyfinRequest(t, http.MethodGet, env.server.URL+"/Users", "admin-token", "")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("users history failure status = %d, body=%s", resp.StatusCode, raw)
	}
}
