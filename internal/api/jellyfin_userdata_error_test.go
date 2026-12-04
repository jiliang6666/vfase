package api

import (
	"fmt"
	"net/http"
	"testing"

	"vfast/internal/userstore"
)

func TestJellyfinFavoriteAndPlayedFailures(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	items := env.srv.currentIndex().AllItems()
	if len(items) == 0 {
		t.Fatal("scan produced no items")
	}
	itemID := items[0].ID

	for _, handler := range []struct {
		name string
		path string
	}{
		{"favorite", "/Users/%s/FavoriteItems/%s"},
		{"played", "/Users/%s/PlayedItems/%s"},
	} {
		t.Run(handler.name, func(t *testing.T) {
			resp, _ := jellyfinRequest(t, http.MethodPost,
				env.server.URL+formatPath(handler.path, "missing", itemID), "admin-token", "")
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unknown user status = %d", resp.StatusCode)
			}
			resp, _ = jellyfinRequest(t, http.MethodPost,
				env.server.URL+formatPath(handler.path, userstore.DefaultUserID, "missing"), "admin-token", "")
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("missing item status = %d", resp.StatusCode)
			}
		})
	}

	execUserStoreSQL(t, env, `DROP TABLE jellyfin_user_data`)
	for _, path := range []string{
		formatPath("/Users/%s/FavoriteItems/%s", userstore.DefaultUserID, itemID),
		formatPath("/Users/%s/PlayedItems/%s", userstore.DefaultUserID, itemID),
	} {
		resp, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+path, "admin-token", "")
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("%s storage failure status = %d, body=%s", path, resp.StatusCode, raw)
		}
	}
}

func formatPath(pattern, userID, itemID string) string {
	return fmt.Sprintf(pattern, userID, itemID)
}
