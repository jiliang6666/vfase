package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/sidecar"
	"vfast/internal/userstore"
)

func TestJellyfinTVHierarchyAfterScan(t *testing.T) {
	env := newTestEnv(t)
	for path, content := range map[string]string{
		"One/tvshow.nfo":             "<tvshow><title>Example Show</title></tvshow>",
		"One/Specials/S00E01.mkv":    "special",
		"One/Season 01/season.nfo":   "<season><title>First Season</title><seasonnumber>1</seasonnumber></season>",
		"One/Season 01/First.mkv":    "one",
		"One/Season 01/First.nfo":    "<episodedetails><title>Zebra</title><season>1</season><episode>1</episode></episodedetails>",
		"One/Season 01/S01E02.mkv":   "two",
		"One/Season 01/S01E02.nfo":   "<episodedetails><title>Alpha</title></episodedetails>",
		"Other/Season 01/S01E01.mkv": "unrelated",
	} {
		filename := filepath.Join(env.root, path)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	poster, err := os.ReadFile(filepath.Join(env.root, "API-001", "poster.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.root, "One", "Season 01", "S01E02-thumb.png"), poster, 0o644); err != nil {
		t.Fatal(err)
	}
	env.scan(t)

	request := func(t *testing.T, path string, status int) []byte {
		t.Helper()
		resp, body := jellyfinRequest(t, http.MethodGet, env.server.URL+path, "read-token", "")
		if resp.StatusCode != status {
			t.Fatalf("GET %s = %d, want %d: %s", path, resp.StatusCode, status, body)
		}
		return body
	}
	shows := decodeJSON[jellyfinItemPage](t, request(t, "/Items?IncludeItemTypes=Series", 200))
	if len(shows.Items) != 2 || shows.Items[0].Name != "Example Show" || !shows.Items[0].IsFolder {
		t.Fatalf("unexpected shows: %+v", shows)
	}
	show := shows.Items[0]
	showRoute := "/Shows/" + show.ID
	seasons := decodeJSON[jellyfinItemPage](t, request(t, showRoute+"/Seasons", 200))
	if len(seasons.Items) != 2 || jellyfinTVNumber(seasons.Items[0].IndexNumber) != 0 ||
		jellyfinTVNumber(seasons.Items[1].IndexNumber) != 1 || seasons.Items[1].Name != "First Season" ||
		seasons.Items[1].ParentID != show.ID || !seasons.Items[1].IsFolder ||
		len(seasons.Items[1].MediaSources) != 0 {
		t.Fatalf("unexpected seasons: %+v", seasons)
	}
	firstSeason := seasons.Items[1]
	episodes := decodeJSON[jellyfinItemPage](t, request(t,
		showRoute+"/Episodes?seasonId="+firstSeason.ID+"&startIndex=1&limit=1", 200))
	if episodes.StartIndex != 1 || episodes.TotalRecordCount != 2 || len(episodes.Items) != 1 {
		t.Fatalf("unexpected page: %+v", episodes)
	}
	episode := episodes.Items[0]
	if episode.Name != "Alpha" || episode.Type != "Episode" || episode.SeriesID != show.ID ||
		episode.SeriesName != show.Name || episode.SeasonID != firstSeason.ID || episode.SeasonName != firstSeason.Name ||
		episode.ParentID != firstSeason.ID || jellyfinTVNumber(episode.IndexNumber) != 2 ||
		jellyfinTVNumber(episode.ParentIndexNumber) != 1 || len(episode.MediaSources) != 1 ||
		episode.ImageTags["Primary"] == "" {
		t.Fatalf("unexpected episode: %+v", episode)
	}
	episodeRoute := "/Items/" + episode.ID
	detail := decodeJSON[jellyfinItem](t, request(t, episodeRoute, 200))
	if detail.ParentID != firstSeason.ID || detail.ID != episode.ID {
		t.Fatalf("unexpected episode details: %+v", detail)
	}
	ancestors := decodeJSON[[]jellyfinItem](t, request(t, episodeRoute+"/Ancestors", 200))
	if len(ancestors) != 3 || ancestors[0].ID != firstSeason.ID || ancestors[1].ID != show.ID ||
		ancestors[2].ID != userstore.PublicLibraryID("lib") {
		t.Fatalf("unexpected episode ancestors: %+v", ancestors)
	}
	children := decodeJSON[jellyfinItemPage](t, request(t, "/Users/"+userstore.DefaultUserID+
		"/Items?ParentId="+firstSeason.ID, 200))
	if len(children.Items) != 2 || children.Items[0].Name != "Zebra" || children.Items[1].ID != episode.ID {
		t.Fatalf("unexpected season children: %+v", children)
	}
	if body := request(t, "/Videos/"+episode.ID+"/stream", 200); string(body) != "two" {
		t.Fatalf("unexpected episode stream: %q", body)
	}
	request(t, "/Videos/"+firstSeason.ID+"/stream", 404)
	request(t, showRoute+"/Episodes?Season=bad", 400)
	request(t, "/Shows/nonexistent/Seasons", 404)
	request(t, showRoute+"/Episodes?SeasonId="+shows.Items[1].ID, 404)
	specials := decodeJSON[jellyfinItemPage](t, request(t, showRoute+"/Episodes?Season=0&EnableUserData=false", 200))
	if len(specials.Items) != 1 || jellyfinTVNumber(specials.Items[0].ParentIndexNumber) != 0 || specials.Items[0].UserData != nil {
		t.Fatalf("unexpected special episodes: %+v", specials)
	}

	t.Run("list options", func(t *testing.T) {
		body := request(t, showRoute+"/Episodes?season=1&startItemId="+episode.ID+"&enableImages=false", 200)
		withoutImages := decodeJSON[jellyfinItemPage](t, body)
		if len(withoutImages.Items) != 1 || withoutImages.Items[0].ID != episode.ID ||
			len(withoutImages.Items[0].ImageTags) != 0 || len(withoutImages.Items[0].BackdropImageTags) != 0 {
			t.Fatalf("episode list with images disabled: %s", body)
		}
		firstTVEpisode := children.Items[0]
		for _, tc := range []struct {
			name  string
			path  string
			count int
			ids   []string
		}{
			{"special seasons", showRoute + "/Seasons?isSpecialSeason=true", 1, []string{seasons.Items[0].ID}},
			{"numeric descending", showRoute + "/Episodes?sortBy=IndexNumber&sortOrder=Descending", 3, []string{episode.ID, firstTVEpisode.ID, specials.Items[0].ID}},
			{"title sort and start item", showRoute + "/Episodes?Season=1&sortBy=SortName&startItemId=" + firstTVEpisode.ID, 1, []string{firstTVEpisode.ID}},
			{"past the end", showRoute + "/Episodes?startIndex=10", 3, nil},
			{"nonexistent season number", showRoute + "/Episodes?season=80", 0, nil},
			{"missing episodes", showRoute + "/Episodes?isMissing=true", 0, nil},
			{"episode is not a parent", "/Items?ParentId=" + episode.ID, 0, nil},
			{"direct series children", "/Items?ParentId=" + show.ID, 2, []string{seasons.Items[0].ID, firstSeason.ID}},
			{"recursive playable children", "/Items?ParentId=" + show.ID + "&Recursive=true&IncludeItemTypes=Video", 3, []string{specials.Items[0].ID, firstTVEpisode.ID, episode.ID}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := request(t, tc.path, http.StatusOK)
				page := decodeJSON[jellyfinItemPage](t, body)
				if page.Items == nil || page.TotalRecordCount != tc.count || len(page.Items) != len(tc.ids) {
					t.Fatalf("unexpected page: %s", body)
				}
				for i, id := range tc.ids {
					if page.Items[i].ID != id {
						t.Fatalf("item %d = %q, want %q", i, page.Items[i].ID, id)
					}
				}
			})
		}
	})

	t.Run("update metadata and rescan", func(t *testing.T) {
		otherShow := shows.Items[1]
		otherRoute := "/Shows/" + otherShow.ID
		otherSeasons := decodeJSON[jellyfinItemPage](t, request(t, otherRoute+"/Seasons", 200))
		otherEpisodes := decodeJSON[jellyfinItemPage](t, request(t, otherRoute+"/Episodes", 200))
		if len(otherSeasons.Items) != 1 || len(otherEpisodes.Items) != 1 {
			t.Fatalf("unexpected second show hierarchy: %+v %+v", otherSeasons, otherEpisodes)
		}
		items := []struct {
			before  jellyfinItem
			sidecar string
			name    string
		}{
			{otherShow, "Other/tvshow.nfo", "Renamed Series"},
			{otherSeasons.Items[0], "Other/Season 01/season.nfo", "Renamed Season"},
			{otherEpisodes.Items[0], "Other/Season 01/S01E01.nfo", "Renamed Episode"},
			{seasons.Items[0], "One/Specials/season.nfo", "Renamed Specials"},
		}
		for _, item := range items {
			path := "/Items/" + item.before.ID
			resp, body := jellyfinRequest(t, http.MethodPost, env.server.URL+path, "admin-token", `{"Name":"`+item.name+`"}`)
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("update %s = %d: %s", path, resp.StatusCode, body)
			}
			data, err := os.ReadFile(filepath.Join(env.root, item.sidecar))
			if err != nil {
				t.Fatal(err)
			}
			meta, err := sidecar.ParseNFO(data)
			if err != nil || meta.ItemType != item.before.Type || meta.Title != item.name {
				t.Fatalf("unexpected %s: %s (%v)", item.sidecar, data, err)
			}
		}
		env.scan(t)
		for _, item := range items {
			detail := decodeJSON[jellyfinItem](t, request(t, "/Items/"+item.before.ID, 200))
			if detail.Name != item.name || detail.ParentID != item.before.ParentID ||
				jellyfinTVNumber(detail.IndexNumber) != jellyfinTVNumber(item.before.IndexNumber) {
				t.Fatalf("updated item changed hierarchy: %+v", detail)
			}
		}
		otherEpisode := otherEpisodes.Items[0]
		updated := decodeJSON[jellyfinItemPage](t, request(t, otherRoute+"/Episodes", 200))
		if len(updated.Items) != 1 || updated.Items[0].ID != otherEpisode.ID ||
			updated.Items[0].SeriesName != "Renamed Series" || updated.Items[0].SeasonName != "Renamed Season" {
			t.Fatalf("updated episode list: %+v", updated)
		}
		for _, container := range []jellyfinItem{otherShow, otherSeasons.Items[0]} {
			resp, body := jellyfinRequest(t, http.MethodDelete, env.server.URL+"/Items/"+container.ID, "admin-token", "")
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("container delete = %d: %s", resp.StatusCode, body)
			}
		}
		if err := os.WriteFile(filepath.Join(env.root, items[2].sidecar), []byte("<episodedetails>"), 0o644); err != nil {
			t.Fatal(err)
		}
		resp, body := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/"+otherEpisode.ID, "admin-token", `{"Name":"Failed Update"}`)
		if resp.StatusCode != http.StatusInternalServerError || !bytes.Contains(body, []byte("failed to save metadata")) {
			t.Fatalf("update with corrupt sidecar = %d: %s", resp.StatusCode, body)
		}
		env.scan(t)
		detail := decodeJSON[jellyfinItem](t, request(t, "/Items/"+otherEpisode.ID, 200))
		if detail.Name != "Renamed Episode" || detail.SeasonID != otherEpisode.SeasonID {
			t.Fatalf("failed update changed indexed episode: %+v", detail)
		}
	})
}

func TestJellyfinTVHierarchyWithoutIndex(t *testing.T) {
	server := &Server{}
	for _, handler := range []http.HandlerFunc{server.handleJellyfinSeasons, server.handleJellyfinEpisodes} {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(http.MethodGet, "/", nil))
		if response.Code != http.StatusServiceUnavailable || !bytes.Contains(response.Body.Bytes(), []byte("index unavailable")) {
			t.Fatalf("missing catalog = %d: %s", response.Code, response.Body.String())
		}
	}
}
