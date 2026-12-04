package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

func TestIncrementalIndexPatchWithoutReload(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	items := env.srv.currentIndex().AllItems()
	if len(items) == 0 {
		t.Fatal("expected scanned items")
	}
	target := items[0]

	// Inject a memory-only sentinel item; a full ReloadIndex from SQLite would wipe it.
	sentinel := model.Item{ID: "mem-sentinel", Type: model.TypeMovie, Name: "Sentinel", LibraryID: target.LibraryID}
	env.srv.applyIndexPatch(func(cur *index.Index) *index.Index {
		return cur.WithUpsertedItem(sentinel)
	})

	// 1. Metadata PUT patches index in place without overwriting from SQLite.
	metaResp, metaEnv := doRequest(t, http.MethodPut,
		env.server.URL+"/api/v1/items/"+target.ID+"/metadata",
		"admin-token",
		`{"name":"Patched Title","genres":["PatchedGenre"],"community_rating":9.5}`,
	)
	metaResp.Body.Close()
	if metaResp.StatusCode != http.StatusOK || metaEnv.Code != CodeOK {
		t.Fatalf("metadata update = %d/%d", metaResp.StatusCode, metaEnv.Code)
	}
	ix := env.srv.currentIndex()
	if _, ok := ix.Item("mem-sentinel"); !ok {
		t.Fatal("metadata update triggered full reload instead of incremental patch")
	}
	updated, ok := ix.Item(target.ID)
	if !ok || updated.Name != "Patched Title" {
		t.Fatalf("patched item = %+v, ok=%t", updated, ok)
	}

	// Lookup immediately reflects updated item without rebuilding a temporary index.
	lookupResp, lookupEnv := doRequest(t, http.MethodPost,
		env.server.URL+"/api/v1/items/lookup",
		"read-token",
		`{"paths":[`+mustJSONString(t, target.Path)+`]}`,
	)
	lookupResp.Body.Close()
	if lookupResp.StatusCode != http.StatusOK || lookupEnv.Code != CodeOK {
		t.Fatalf("lookup = %d/%d", lookupResp.StatusCode, lookupEnv.Code)
	}
	var lookupData struct {
		Items []struct {
			Item struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"item"`
		} `json:"items"`
	}
	if err := json.Unmarshal(lookupEnv.Data, &lookupData); err != nil {
		t.Fatal(err)
	}
	if len(lookupData.Items) != 1 || lookupData.Items[0].Item.Name != "Patched Title" {
		t.Fatalf("lookup did not reflect patched metadata: %+v", lookupData)
	}

	// 2. Image upload patches item.Images in place without full reload.
	var imgBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&imgBuf, img); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost,
		env.server.URL+"/api/v1/items/"+target.ID+"/images/Primary", &imgBuf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "image/png")
	uploadResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	uploadResp.Body.Close()
	if uploadResp.StatusCode != http.StatusOK {
		t.Fatalf("image upload status = %d", uploadResp.StatusCode)
	}
	if _, ok := env.srv.currentIndex().Item("mem-sentinel"); !ok {
		t.Fatal("image upload triggered full reload instead of incremental patch")
	}

	// 3. DELETE /Items/{id} removes only target item from index in place.
	delReq, err := http.NewRequest(http.MethodDelete, env.server.URL+"/Items/"+target.ID+"?api_key=admin-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d", delResp.StatusCode)
	}
	afterDelete := env.srv.currentIndex()
	if _, ok := afterDelete.Item(target.ID); ok {
		t.Fatal("deleted item still in index")
	}
	if _, ok := afterDelete.Item("mem-sentinel"); !ok {
		t.Fatal("delete triggered full reload instead of incremental patch")
	}
	if matches := afterDelete.LookupPath(filepath.Clean(target.Path)); len(matches) != 0 {
		t.Fatalf("lookup index still returned deleted item: %v", matches)
	}
}

func TestConcurrentIndexMutationsCoalesce(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	ix := env.srv.currentIndex()
	items := ix.AllItems()
	if len(items) == 0 {
		t.Fatal("expected scanned items")
	}
	const workers = 24
	adds := make([]index.Mutation, 0, workers)
	for i := 0; i < workers; i++ {
		item := model.Item{
			ID: fmt.Sprintf("batch-%02d", i), Name: "Queued",
			Type: model.TypeMovie, LibraryID: items[0].LibraryID,
		}
		adds = append(adds, index.Mutation{Upsert: &item})
	}
	env.srv.applyItemMutations(adds)

	previousDelay := indexMutationBatchDelay
	indexMutationBatchDelay = time.Second
	defer func() { indexMutationBatchDelay = previousDelay }()

	ix = env.srv.currentIndex()
	before := ix.Version()
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			item, ok := ix.Item(fmt.Sprintf("batch-%02d", i))
			if !ok {
				t.Errorf("synthetic item batch-%02d missing", i)
				return
			}
			item.Name = fmt.Sprintf("Batch %02d", i)
			env.srv.applyItemMutation(index.Mutation{Upsert: &item})
		}(i)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		env.srv.indexBatchMu.Lock()
		pending := len(env.srv.indexPending)
		env.srv.indexBatchMu.Unlock()
		if pending == workers {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d/%d mutations queued before flush", pending, workers)
		}
		time.Sleep(time.Millisecond)
	}
	wg.Wait()

	after := env.srv.currentIndex()
	if delta := after.Version() - before; delta != 1 {
		t.Fatalf("index rebuilt %d times for one concurrent batch", delta)
	}
	for i := 0; i < workers; i++ {
		id := fmt.Sprintf("batch-%02d", i)
		item, ok := after.Item(id)
		if !ok || item.Name != fmt.Sprintf("Batch %02d", i) {
			t.Fatalf("batched update %s = %+v ok=%v", id, item, ok)
		}
	}
}

func TestCurrentMutationsDropsSupersededRevisions(t *testing.T) {
	current := model.Item{ID: "item", Name: "Newest", ChangeRevision: 7}
	ix := index.Build([]model.Item{current}, nil)
	older := model.Item{ID: "item", Name: "Older", ChangeRevision: 6}
	newer := model.Item{ID: "item", Name: "Newest again", ChangeRevision: 7}
	filtered := currentMutations(ix, []index.Mutation{
		{Upsert: &older},
		{Upsert: &newer},
	})
	if len(filtered) != 0 {
		t.Fatalf("superseded revisions were not dropped: %+v", filtered)
	}

	base := index.Build([]model.Item{{ID: "item", Name: "Base", ChangeRevision: 5}}, nil)
	revisionSix := model.Item{ID: "item", Name: "Six", ChangeRevision: 6}
	revisionFive := model.Item{ID: "item", Name: "Five", ChangeRevision: 5}
	filtered = currentMutations(base, []index.Mutation{
		{Upsert: &revisionSix},
		{Upsert: &revisionFive},
	})
	if len(filtered) != 1 || filtered[0].Upsert == nil || filtered[0].Upsert.ChangeRevision != 6 {
		t.Fatalf("same-batch revision ordering = %+v", filtered)
	}
}

func mustJSONString(t *testing.T, v string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
