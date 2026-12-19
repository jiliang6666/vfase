package userstore

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"

	"vfast/internal/model"
)

// userDataSnapshot holds an immutable per-user view of jellyfin_user_data.
// Callers must treat returned maps as read-only; mutations always publish a new snapshot.
type userDataSnapshot struct {
	all   map[string]model.UserData
	flags map[string]model.UserData
}

// userDataCache provides lock-free reads for per-user snapshots with strict
// write-through invalidation and generation checks so concurrent reads never
// publish stale snapshots after a write commits.
type userDataCache struct {
	mu        sync.Mutex
	globalGen uint64
	userGen   map[string]uint64
	entries   map[string]*userDataSnapshot
	published atomic.Pointer[map[string]*userDataSnapshot]
	rev       atomic.Uint64
	closed    atomic.Bool
}

func newUserDataCache() *userDataCache {
	c := &userDataCache{
		userGen: make(map[string]uint64),
		entries: make(map[string]*userDataSnapshot),
	}
	empty := make(map[string]*userDataSnapshot)
	c.published.Store(&empty)
	return c
}

func (c *userDataCache) get(userID string) (*userDataSnapshot, bool) {
	if c == nil || c.closed.Load() {
		return nil, false
	}
	snapMap := c.published.Load()
	if snapMap == nil {
		return nil, false
	}
	snap, ok := (*snapMap)[userID]
	return snap, ok
}

func (c *userDataCache) startLoad(userID string) (globalGen, userGen uint64) {
	c.mu.Lock()
	globalGen = c.globalGen
	userGen = c.userGen[userID]
	c.mu.Unlock()
	return globalGen, userGen
}

func (c *userDataCache) storeIfFresh(userID string, globalGen, userGen uint64, snap *userDataSnapshot) {
	if c == nil || snap == nil || c.closed.Load() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Load() || c.globalGen != globalGen || c.userGen[userID] != userGen {
		return
	}
	c.entries[userID] = snap
	c.publishLocked()
}

func (c *userDataCache) invalidateUser(userID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.userGen[userID]++
	delete(c.entries, userID)
	c.publishLocked()
	c.rev.Add(1)
	c.mu.Unlock()
}

func (c *userDataCache) invalidateAll(markClosed bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if markClosed {
		c.closed.Store(true)
	}
	c.globalGen++
	clear(c.entries)
	c.publishLocked()
	c.rev.Add(1)
	c.mu.Unlock()
}

func (c *userDataCache) revision() uint64 {
	if c == nil {
		return 0
	}
	return c.rev.Load()
}

func (c *userDataCache) publishLocked() {
	next := make(map[string]*userDataSnapshot, len(c.entries))
	maps.Copy(next, c.entries)
	c.published.Store(&next)
}

// DataRevision returns a monotonic revision number that advances whenever
// persisted user data changes. It is safe for lock-free reads (e.g. HTTP ETag).
func (s *Store) DataRevision() uint64 {
	if s == nil {
		return 0
	}
	return s.dataCache.revision()
}

func (s *Store) loadUserDataSnapshot(ctx context.Context, userID string) (*userDataSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if snap, ok := s.dataCache.get(userID); ok {
		return snap, nil
	}
	var globalGen, userGen uint64
	if s.dataCache != nil {
		globalGen, userGen = s.dataCache.startLoad(userID)
	}
	rows, err := s.reader().QueryContext(ctx, `
SELECT ud.item_id, ud.playback_position_ticks, ud.play_count, ud.played, ud.is_favorite,
       ud.last_played_date, ud.updated_at,
       COALESCE(wi.total_ms, 0),
       ud.rating_half_steps
FROM jellyfin_user_data ud
LEFT JOIN (
  SELECT item_id, SUM(watched_milliseconds) AS total_ms
  FROM playback_watch_intervals
  WHERE user_id = ?
  GROUP BY item_id
) wi ON wi.item_id = ud.item_id
WHERE ud.user_id = ?`, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("list user data: %w", err)
	}
	defer rows.Close()

	all := make(map[string]model.UserData)
	flags := make(map[string]model.UserData)
	for rows.Next() {
		var value model.UserData
		var played, favorite int
		var rating sql.NullInt64
		value.UserID = userID
		if err := rows.Scan(&value.ItemID, &value.PlaybackPositionTicks, &value.PlayCount,
			&played, &favorite, &value.LastPlayedDate, &value.UpdatedAt, &value.WatchedMilliseconds,
			&rating); err != nil {
			return nil, fmt.Errorf("scan user data: %w", err)
		}
		value.Played = played != 0
		value.IsFavorite = favorite != 0
		value.Rating = ratingFromHalfSteps(rating)
		all[value.ItemID] = value
		if value.Played || value.IsFavorite || value.LastPlayedDate != "" {
			flags[value.ItemID] = value
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	snap := &userDataSnapshot{all: all, flags: flags}
	if s.dataCache != nil {
		s.dataCache.storeIfFresh(userID, globalGen, userGen, snap)
	}
	return snap, nil
}
