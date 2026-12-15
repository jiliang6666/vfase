package userstore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestRecommendationDislikesCRUDAndValidation(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatalf("open userstore: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate userstore: %v", err)
	}

	// Empty list for new user.
	list, err := store.ListRecommendationDislikes(ctx, "user-1", "")
	if err != nil {
		t.Fatalf("list empty dislikes: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("expected empty list, got %d", len(list))
	}
	if emptyUser, err := store.ListRecommendationDislikes(ctx, "  ", ""); err != nil || len(emptyUser) != 0 {
		t.Fatalf("expected empty list for blank user, got %v %v", emptyUser, err)
	}

	// Upsert item hide (default action hide, weight 0).
	itemRule, err := store.UpsertRecommendationDislike(ctx, RecommendationDislike{
		UserID:      "user-1",
		TargetType:  DislikeTargetItem,
		TargetKey:   "item-abc",
		TargetLabel: "ABC-123",
	})
	if err != nil {
		t.Fatalf("upsert item dislike: %v", err)
	}
	if itemRule.ID == "" || itemRule.Action != DislikeActionHide || itemRule.Weight != 0 {
		t.Fatalf("unexpected item rule: %+v", itemRule)
	}

	// Upsert tag downweight (default action downweight, default weight 0.35, normalized lowercase).
	tagRule, err := store.UpsertRecommendationDislike(ctx, RecommendationDislike{
		UserID:     "user-1",
		TargetType: DislikeTargetTag,
		TargetKey:  "  SciFi  ",
	})
	if err != nil {
		t.Fatalf("upsert tag dislike: %v", err)
	}
	if tagRule.TargetKey != "scifi" || tagRule.TargetLabel != "SciFi" ||
		tagRule.Action != DislikeActionDownweight || tagRule.Weight != DefaultDownweightFactor {
		t.Fatalf("unexpected tag rule: %+v", tagRule)
	}

	// Conflict update preserves ID and updates weight/action.
	updatedTag, err := store.UpsertRecommendationDislike(ctx, RecommendationDislike{
		UserID:      "user-1",
		TargetType:  DislikeTargetTag,
		TargetKey:   "scifi",
		TargetLabel: "科幻",
		Action:      DislikeActionDownweight,
		Weight:      0.2,
	})
	if err != nil {
		t.Fatalf("update tag dislike: %v", err)
	}
	if updatedTag.ID != tagRule.ID || updatedTag.TargetLabel != "科幻" || updatedTag.Weight != 0.2 {
		t.Fatalf("unexpected updated tag rule: %+v", updatedTag)
	}

	// List all and filtered by target_type.
	all, err := store.ListRecommendationDislikes(ctx, "user-1", "")
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 dislikes, got %d (err=%v)", len(all), err)
	}
	onlyTags, err := store.ListRecommendationDislikes(ctx, "user-1", DislikeTargetTag)
	if err != nil || len(onlyTags) != 1 || onlyTags[0].ID != tagRule.ID {
		t.Fatalf("expected 1 tag dislike, got %+v (err=%v)", onlyTags, err)
	}

	// Validation errors.
	if _, err := store.UpsertRecommendationDislike(ctx, RecommendationDislike{
		UserID: "user-1", TargetType: "invalid", TargetKey: "k",
	}); err == nil {
		t.Fatal("expected error for invalid target_type")
	}
	if _, err := store.UpsertRecommendationDislike(ctx, RecommendationDislike{
		UserID: "user-1", TargetType: DislikeTargetPerson, TargetKey: "actor", Action: "bad",
	}); err == nil {
		t.Fatal("expected error for invalid action")
	}
	if _, err := store.UpsertRecommendationDislike(ctx, RecommendationDislike{
		UserID: "user-1", TargetType: DislikeTargetPerson, TargetKey: "actor", Action: DislikeActionDownweight, Weight: 1.5,
	}); err == nil {
		t.Fatal("expected error for weight >= 1")
	}

	// Delete existing & missing.
	deleted, err := store.DeleteRecommendationDislike(ctx, itemRule.ID)
	if err != nil || !deleted {
		t.Fatalf("expected delete true, got %v %v", deleted, err)
	}
	deletedAgain, err := store.DeleteRecommendationDislike(ctx, itemRule.ID)
	if err != nil || deletedAgain {
		t.Fatalf("expected second delete false, got %v %v", deletedAgain, err)
	}
	if blankDel, err := store.DeleteRecommendationDislike(ctx, "  "); err != nil || blankDel {
		t.Fatalf("expected blank delete false, got %v %v", blankDel, err)
	}
}
