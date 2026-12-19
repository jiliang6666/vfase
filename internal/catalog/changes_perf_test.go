package catalog

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"vfast/internal/model"
)

func makePerfItem(id string, revTS int64) model.Item {
	item := fullItem(id)
	item.UpdatedAt = revTS
	srcID := "src-" + id
	for si := range item.Sources {
		item.Sources[si].ID = srcID
		item.Sources[si].ItemID = id
		for st := range item.Sources[si].Streams {
			item.Sources[si].Streams[st].SourceID = srcID
			item.Sources[si].Streams[st].ItemID = id
		}
	}
	return item
}

func TestStoreChangesLargeRelationScanAndWriteSync(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Empty state & ahead revision fast-path assertions.
	seq0, clean0 := store.WriteSync()
	if !clean0 || seq0 == 0 {
		t.Fatalf("WriteSync after migrate = (%d, %v), want clean non-zero", seq0, clean0)
	}
	aheadZero := int64(0)
	emptyPage, err := store.Changes(ctx, &aheadZero, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyPage.Items) != 0 || emptyPage.NextRevision != 0 {
		t.Fatalf("empty Changes = %+v", emptyPage)
	}

	// Exceed fullRelationAttachThreshold (400) so Changes exercises the single-pass attachRelations branch.
	const count = 420
	items := make([]model.Item, count)
	for i := range items {
		items[i] = makePerfItem(fmt.Sprintf("bulk-%04d", i), int64(1000+i))
	}
	if err := store.UpsertItems(ctx, items); err != nil {
		t.Fatal(err)
	}
	seq1, clean1 := store.WriteSync()
	if !clean1 || seq1 <= seq0 {
		t.Fatalf("WriteSync after UpsertItems = (%d, %v), prev=%d", seq1, clean1, seq0)
	}

	snap, rev, err := store.LoadSnapshotWithRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Items) != count || rev != int64(count) {
		t.Fatalf("LoadSnapshotWithRevision = (%d items, rev=%d), want (%d, %d)", len(snap.Items), rev, count, count)
	}
	gotRev, err := store.ChangeStateRevision(ctx)
	if err != nil || gotRev != rev {
		t.Fatalf("ChangeStateRevision = (%d, %v), want %d", gotRev, err, rev)
	}

	afterZero := int64(0)
	largePage, err := store.Changes(ctx, &afterZero, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(largePage.Items) != count || largePage.NextRevision != int64(count) {
		t.Fatalf("large Changes = (%d items, rev=%d)", len(largePage.Items), largePage.NextRevision)
	}
	for i, item := range largePage.Items {
		if len(item.Genres) != 2 || len(item.Tags) != 2 || len(item.Images) != 2 || len(item.Sources) != 1 || len(item.Sources[0].Streams) != 3 {
			t.Fatalf("item[%d] relations incomplete: %+v", i, item)
		}
	}

	// Deletion, person update, and date_created repair must advance WriteSync cleanly.
	if err := store.UpdateDateCreated(ctx, map[string]string{"bulk-0000": "2024-02-03T04:05:06Z"}); err != nil {
		t.Fatal(err)
	}
	seq2, _ := store.WriteSync()
	if seq2 <= seq1 {
		t.Fatalf("UpdateDateCreated did not advance WriteSync (%d <= %d)", seq2, seq1)
	}
	if err := store.UpsertPerson(ctx, model.Person{ID: "p-extra", Name: "Extra"}); err != nil {
		t.Fatal(err)
	}
	seq3, _ := store.WriteSync()
	if seq3 <= seq2 {
		t.Fatalf("UpsertPerson did not advance WriteSync (%d <= %d)", seq3, seq2)
	}
	if err := store.DeleteItems(ctx, []string{"bulk-0001"}); err != nil {
		t.Fatal(err)
	}
	seq4, _ := store.WriteSync()
	if seq4 <= seq3 {
		t.Fatalf("DeleteItems did not advance WriteSync (%d <= %d)", seq4, seq3)
	}

	// Beyond-max since returns empty slice without failing relation attachment.
	futurePage, err := store.Changes(ctx, nil, 9_999_999)
	if err != nil {
		t.Fatal(err)
	}
	if len(futurePage.Items) != 0 || futurePage.NextRevision != int64(count) {
		t.Fatalf("future since Changes = %+v", futurePage)
	}

	// Closed store triggers error paths in ChangeStateRevision and LoadSnapshotWithRevision.
	store.Close()
	if _, err := store.ChangeStateRevision(ctx); err == nil {
		t.Fatal("ChangeStateRevision on closed store should fail")
	}
	if _, _, err := store.LoadSnapshotWithRevision(ctx); err == nil {
		t.Fatal("LoadSnapshotWithRevision on closed store should fail")
	}
}

func BenchmarkStoreChangesLargeCatalog(b *testing.B) {
	store, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		b.Fatal(err)
	}

	const count = 2000
	items := make([]model.Item, count)
	for i := range items {
		it := makePerfItem(fmt.Sprintf("bench-%05d", i), int64(1000+i))
		for imgIdx := 0; imgIdx < 10; imgIdx++ {
			it.Images = append(it.Images, model.Image{
				Type:      model.ImageBackdrop,
				Index:     imgIdx + 1,
				Path:      fmt.Sprintf("/img/fanart-%d-%d.jpg", i, imgIdx),
				SizeBytes: 1000,
				ETag:      "etag",
				Source:    "folder",
			})
		}
		items[i] = it
	}
	if err := store.UpsertItems(ctx, items); err != nil {
		b.Fatal(err)
	}

	zero := int64(0)
	caughtUp := int64(count)
	b.ReportAllocs()
	b.ResetTimer()
	b.Run("after_revision_0", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			page, err := store.Changes(ctx, &zero, 0)
			if err != nil || len(page.Items) != count {
				b.Fatalf("Changes = (%d, %v)", len(page.Items), err)
			}
		}
	})
	b.Run("caught_up_poll", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			page, err := store.Changes(ctx, &caughtUp, 0)
			if err != nil || len(page.Items) != 0 {
				b.Fatalf("caught_up Changes = (%d, %v)", len(page.Items), err)
			}
		}
	})
}
