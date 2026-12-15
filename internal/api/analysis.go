package api

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/index"
	"vfast/internal/model"
)

type similarItemView struct {
	// Item 是候选条目及其元数据完整度。
	Item           itemView             `json:"item"`
	Recommendation model.Recommendation `json:"recommendation"`
	// Score 是候选集内归一化后的综合相似度。
	Score float64 `json:"score"`
	// VisualScore/RhythmScore/AudioScore 是零模型内容通道得分。
	VisualScore float64 `json:"visual_score"`
	RhythmScore float64 `json:"rhythm_score"`
	AudioScore  float64 `json:"audio_score"`
	// TagScore/GenreScore/CastScore 是元数据回退通道得分。
	TagScore   float64 `json:"tag_score"`
	GenreScore float64 `json:"genre_score"`
	CastScore  float64 `json:"cast_score"`
	// RatingScore 是当前用户个人星级通道得分，未评分时为中性 0.5。
	RatingScore float64 `json:"rating_score"`
	// FeedbackScore 是推荐归因离线统计的接受率通道得分。
	FeedbackScore float64 `json:"feedback_score"`
	// Duplicate 表示采样帧 pHash 判定为近重复。
	Duplicate bool `json:"duplicate,omitempty"`
	// PhashDistance 是最近采样帧的汉明距离，仅在有有效 pHash 时返回。
	PhashDistance int `json:"phash_distance,omitempty"`
	// Reasons 是人类可读的相似原因，最多保留四条。
	Reasons []string `json:"reasons,omitempty"`
}

// handleItemSimilar 处理 GET /api/v1/items/{id}/similar。
//
// 权限：read。优先使用零模型视觉、节奏、音频特征；缺少特征时回退到
// 标签、题材、演员、系列与工作室。limit 默认 20，最大 200。
// library_id 可限制候选库；user_id 决定个人星级通道与星级筛选的数据来源。
// rating_weight/feedback_weight 可单次覆盖通道权重。条目不存在返回 1200，
// 媒体库或用户不存在返回 1001，limit 非法返回 1001，索引未建立返回 1900。
func (s *Server) handleItemSimilar(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	query := r.URL.Query()
	limit := 20
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		limit = value
	}
	libraryID := query.Get("library_id")
	if libraryID == "" {
		libraryID = query.Get("library")
	}
	if libraryID != "" {
		if _, ok := s.libraryByID(libraryID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}
	weights := s.currentSettings().Similarity
	if code := applySimilarityWeightOverrides(query, &weights); code != CodeOK {
		respondError(w, code)
		return
	}
	ratingFilter, code := parseRatingFilter(query)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userID := defaultRecommendationUser(query.Get("user_id"))
	if s.users != nil && !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	if s.users == nil && ratingFilter.active() {
		respondError(w, CodeInternal)
		return
	}
	var feedback index.SimilarFeedback
	if s.users != nil && (weights.Rating > 0 || ratingFilter.active()) {
		ratings, err := s.personalRatings(r, userID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		feedback.Ratings = ratings
	}
	if s.users != nil && weights.Feedback > 0 {
		acceptance, err := s.users.RecommendationAcceptance(r.Context())
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		feedback.Acceptance = acceptance
	}
	if s.users != nil {
		dislikes, err := s.users.ListRecommendationDislikes(r.Context(), userID, "")
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		applyDislikesToFeedback(dislikes, &feedback, nil)
	}
	var allowed map[string]struct{}
	if ratingFilter.active() {
		allowed = make(map[string]struct{}, len(feedback.Ratings))
		for itemID, rating := range feedback.Ratings {
			value := rating
			if ratingFilter.matches(&value) {
				allowed[itemID] = struct{}{}
			}
		}
	}
	results := ix.WithSimilarityWeights(weights).
		SimilarInLibraryFiltered(item.ID, limit, libraryID, feedback, allowed)
	items := make([]similarItemView, 0, len(results))
	recommendationID := rand.Text()
	for rank, result := range results {
		items = append(items, similarItemView{
			Item: viewItem(result.Item),
			Recommendation: model.Recommendation{
				ID: recommendationID, SourceItemID: item.ID, ItemID: result.Item.ID, Rank: rank + 1,
			},
			Score:         result.Score,
			VisualScore:   result.VisualScore,
			RhythmScore:   result.RhythmScore,
			AudioScore:    result.AudioScore,
			TagScore:      result.TagScore,
			GenreScore:    result.GenreScore,
			CastScore:     result.CastScore,
			RatingScore:   result.RatingScore,
			FeedbackScore: result.FeedbackScore,
			Duplicate:     result.Duplicate,
			PhashDistance: result.PhashDistance,
			Reasons:       result.Reasons,
		})
	}
	if s.users != nil && len(results) > 0 && query.Get("track") != "false" {
		ids := make([]string, 0, len(results))
		for _, result := range results {
			ids = append(ids, result.Item.ID)
		}
		if err := s.users.RecordImpressions(r.Context(), item.ID, ids); err != nil {
			s.log.Warn("record recommendation impressions failed", "error", err)
		}
	}
	respondOK(w, map[string]interface{}{
		"item":  viewItem(item),
		"items": items,
	})
}

// applySimilarityWeightOverrides 分别解析两个权重参数，避免相同权重值在
// map 中以查询值作为键时互相覆盖。
func applySimilarityWeightOverrides(query url.Values, weights *index.SimilarityWeights) int {
	for _, override := range []struct {
		name   string
		target *float64
	}{
		{name: "rating_weight", target: &weights.Rating},
		{name: "feedback_weight", target: &weights.Feedback},
	} {
		raw := strings.TrimSpace(query.Get(override.name))
		if raw == "" {
			continue
		}
		value, code := parseWeightOverride(raw)
		if code != CodeOK {
			return code
		}
		*override.target = value
	}
	return CodeOK
}

// handleAnalysisStatus 处理 GET /api/v1/analysis/status。
//
// 权限：read。返回分析库是否启用、特征版本、内存队列长度、持久化待处理
// 任务数、特征统计与最近分析时间。分析库故障返回 1900。
func (s *Server) handleAnalysisStatus(w http.ResponseWriter, r *http.Request) {
	if s.analysis == nil {
		respondOK(w, map[string]interface{}{
			"enabled":         false,
			"feature_version": feature.Version,
		})
		return
	}
	stats, err := s.analysis.Stats(r.Context())
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	pending, _ := s.analysis.PendingJobs(r.Context())
	respondOK(w, map[string]interface{}{
		"enabled":          true,
		"feature_version":  feature.Version,
		"queued":           len(s.analysisQueue),
		"pending":          pending,
		"total":            stats.Total,
		"ok":               stats.OK,
		"failed":           stats.Failed,
		"last_analyzed_at": stats.LastAnalyzedAt,
	})
}

// enqueueAnalysis 把条目加入持久化任务表和内存队列。
//
// 只接受当前索引中存在的条目；重复 ID 由 pushAnalysis 去重。
// 返回本次真正入队的条目数。
func (s *Server) enqueueAnalysis(ids []string) int {
	if s.analysis == nil || len(ids) == 0 {
		return 0
	}
	ix := s.currentIndex()
	if ix == nil {
		return 0
	}
	queued := 0
	for _, id := range ids {
		if id == "" {
			continue
		}
		item, ok := ix.Item(id)
		if !ok || item.IsTVContainer() {
			continue
		}
		if err := s.analysis.EnqueueJob(s.analysisCtx, item.ID, feature.MediaFingerprintOf(item)); err != nil {
			s.log.Warn("enqueue analysis job failed", "item_id", id, "error", err)
			continue
		}
		if s.pushAnalysis(id) {
			queued++
		}
	}
	return queued
}

// StartAnalysisBackfill 将缺失或过期特征加入后台队列。
func (s *Server) StartAnalysisBackfill(ctx context.Context) (int, error) {
	return s.queueAnalysisBackfill(ctx, true)
}

func (s *Server) requestAnalysisBackfill(ctx context.Context, retryFailed bool) (int, error) {
	if s.analysis == nil {
		return 0, errors.New("analysis database unavailable")
	}
	queued, err := s.queueAnalysisBackfill(ctx, retryFailed)
	s.startAnalysisWorkers()
	return queued, err
}

func (s *Server) queueAnalysisBackfill(ctx context.Context, retryFailed bool) (int, error) {
	if s.analysis == nil {
		return 0, nil
	}
	ids, err := s.persistAnalysisBackfill(ctx, retryFailed)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		s.pushAnalysis(id)
	}
	return len(ids), nil
}

func (s *Server) persistAnalysisBackfill(ctx context.Context, retryFailed bool) ([]string, error) {
	lock, err := s.analysis.TryAnalysisLock(true)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	snapshot, err := s.store.LoadSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	existing, err := s.analysis.LoadAll(ctx)
	if err != nil {
		return nil, err
	}
	byItem := make(map[string]feature.Feature, len(existing))
	for _, value := range existing {
		byItem[value.ItemID] = value
	}
	var jobs []featurestore.Job
	for _, item := range snapshot.Items {
		if item.IsTVContainer() {
			continue
		}
		value, ok := byItem[item.ID]
		if ok && value.Matches(item) {
			continue
		}
		if ok {
			media, err := s.analysis.AdoptLegacy(ctx, item, value)
			if err != nil {
				return nil, err
			}
			if media != "" {
				s.analysisDirty.Store(true)
				continue
			}
		}
		jobs = append(jobs, featurestore.Job{ItemID: item.ID, Fingerprint: feature.MediaFingerprintOf(item)})
	}
	return s.analysis.EnqueueBackfill(ctx, jobs, retryFailed)
}

// ResumeAnalysis 将持久化的待处理任务重新放回内存队列。
func (s *Server) ResumeAnalysis(ctx context.Context) error {
	return s.enqueueDueJobs(ctx, 0)
}

// adoptLegacyFeatures 让缺少媒体身份的旧特征沿用到当前条目。
//
// 旧特征只记录扫描指纹，扫描算法或 sidecar 变化会让它失配，进而把整库重新
// 排进分析队列。特征只描述视频内容：视频文件在分析之后没有被修改时直接沿用
// 旧特征，只更新身份指纹，不重新跑 ffmpeg。
func (s *Server) adoptLegacyFeatures(ctx context.Context, items []model.Item, features []feature.Feature) {
	var itemsByID map[string]int
	for i := range features {
		value := features[i]
		if value.MediaFingerprint != "" || !value.Valid() {
			continue
		}
		if itemsByID == nil {
			itemsByID = make(map[string]int, len(items))
			for position := range items {
				itemsByID[items[position].ID] = position
			}
		}
		position, ok := itemsByID[value.ItemID]
		if !ok {
			continue
		}
		item := items[position]
		media, err := s.analysis.AdoptLegacy(ctx, item, value)
		if err != nil {
			s.log.Warn("adopt legacy feature failed", "item_id", value.ItemID, "error", err)
			continue
		}
		if media == "" {
			continue
		}
		features[i].Fingerprint = item.Fingerprint
		features[i].MediaFingerprint = media
	}
}

// startAnalysisWorkers 启动配置数量的分析 worker 与一个调度器。
func (s *Server) startAnalysisWorkers() {
	if s.analysis == nil {
		return
	}
	s.analysisWorkMu.Lock()
	defer s.analysisWorkMu.Unlock()
	if s.analysisWorked || s.analysisCtx.Err() != nil {
		return
	}
	s.analysisWorked = true
	for range s.analysisWorkerCount {
		s.analysisWG.Add(1)
		go s.analysisWorker(s.analysisCtx)
	}
	s.analysisWG.Add(1)
	go s.analysisDispatcher(s.analysisCtx)
}

// analysisDispatcher 负责周期任务：刷新脏索引、恢复到期任务、检测外部特征变化。
//
// 重载与到期检查使用不同周期，均由同一调度协程串行处理；ctx 结束时退出。
func (s *Server) analysisDispatcher(ctx context.Context) {
	defer s.analysisWG.Done()
	reloadTicker := time.NewTicker(2 * time.Second)
	dueTicker := time.NewTicker(5 * time.Second)
	defer reloadTicker.Stop()
	defer dueTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-reloadTicker.C:
			if s.analysisDirty.Swap(false) {
				if err := s.reloadFeatures(ctx); err != nil {
					s.analysisDirty.Store(true)
					s.log.Warn("reload features after analysis failed", "error", err)
				}
			}
		case <-dueTicker.C:
			if err := s.enqueueDueJobs(ctx, 200); err != nil {
				s.log.Warn("load due analysis jobs failed", "error", err)
			}
			s.detectExternalAnalysisChanges(ctx)
		}
	}
}

// detectExternalAnalysisChanges 比较分析库统计快照，发现其他进程写入特征时
// 标记索引为脏，等待下一次重载。
//
// 首次调用只建立基线，不触发重载；统计查询失败时保留原状态。
func (s *Server) detectExternalAnalysisChanges(ctx context.Context) {
	if s.analysis == nil {
		return
	}
	stats, err := s.analysis.Stats(ctx)
	if err != nil {
		return
	}
	key := fmt.Sprintf("%d:%d:%d:%d", stats.Total, stats.OK, stats.LastAnalyzedAt, stats.WithMediaFingerprint)
	previous, _ := s.analysisState.Load().(string)
	s.analysisState.Store(key)
	if previous != "" && previous != key {
		s.analysisDirty.Store(true)
	}
}

// analysisWorker 串行消费分析队列，直到服务上下文结束。
func (s *Server) analysisWorker(ctx context.Context) {
	defer s.analysisWG.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case itemID := <-s.analysisQueue:
			s.analyzeItem(ctx, itemID)
		}
	}
}

// pushAnalysis 尝试把条目放入内存队列。
//
// 同一 ID 只允许存在一个在途任务；队列满时回滚去重标记并返回 false。
func (s *Server) pushAnalysis(itemID string) bool {
	s.analysisMu.Lock()
	if _, exists := s.analysisQueued[itemID]; exists {
		s.analysisMu.Unlock()
		return false
	}
	s.analysisQueued[itemID] = struct{}{}
	s.analysisMu.Unlock()
	select {
	case s.analysisQueue <- itemID:
		return true
	default:
		s.analysisMu.Lock()
		delete(s.analysisQueued, itemID)
		s.analysisMu.Unlock()
		return false
	}
}

// enqueueDueJobs 读取已到重试时间的持久化任务并放回内存队列。
func (s *Server) enqueueDueJobs(ctx context.Context, limit int) error {
	if s.analysis == nil {
		return nil
	}
	jobs, err := s.analysis.DueJobs(ctx, limit)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		s.pushAnalysis(job.ItemID)
	}
	return nil
}

// analyzeItem 提取并保存单个条目的特征。
//
// 流程：校验条目仍在索引中 -> 命中有效特征则跳过 -> 调用 ffmpeg/ffprobe
// 提取 -> 再次确认指纹未变化 -> 写 analysis.db 并删除任务。
// 失败时记录 analysis_runs、安排退避重试并发布 analysis.failed 事件。
func (s *Server) analyzeItem(ctx context.Context, itemID string) {
	defer func() {
		s.analysisMu.Lock()
		delete(s.analysisQueued, itemID)
		s.analysisMu.Unlock()
	}()
	if s.analysis == nil {
		return
	}
	lock, err := s.analysis.TryAnalysisLock(false)
	if err != nil {
		if !errors.Is(err, featurestore.ErrAnalysisRunning) {
			s.log.Warn("lock video analysis failed", "item_id", itemID, "error", err)
		}
		return
	}
	defer lock.Close()

	ix := s.currentIndex()
	if ix == nil {
		return
	}
	item, ok := ix.Item(itemID)
	if !ok || item.IsTVContainer() {
		_ = s.analysis.DeleteJob(ctx, itemID)
		return
	}
	existing, found, err := s.analysis.Get(ctx, itemID)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("read video feature failed", "item_id", itemID, "error", err)
		}
		return
	}
	if found && existing.Matches(item) {
		_ = s.analysis.DeleteJob(ctx, itemID)
		return
	}
	if found {
		media, err := s.analysis.AdoptLegacy(ctx, item, existing)
		if err != nil {
			s.log.Warn("adopt legacy feature failed", "item_id", itemID, "error", err)
			return
		}
		if media != "" {
			_ = s.analysis.DeleteJob(ctx, itemID)
			s.analysisDirty.Store(true)
			return
		}
	}

	media := feature.MediaFingerprintOf(item)
	started := time.Now().Unix()
	extractor := s.currentExtractor()
	entry, entryErr := s.itemTrickplayEntry(extractor, item)
	var value feature.Feature
	var preview feature.Trickplay
	if entryErr == nil {
		value, preview, err = extractor.ExtractWithTrickplay(ctx, item.Path)
	} else {
		value, err = extractor.Extract(ctx, item.Path)
	}
	if err != nil {
		if ctx.Err() == nil {
			if saveErr := s.analysis.SaveFailed(ctx, itemID, item.Fingerprint, started, err); saveErr != nil {
				s.log.Warn("record analysis failure failed", "item_id", itemID, "error", saveErr)
			}
			if failErr := s.analysis.FailJob(ctx, itemID, err); failErr != nil {
				s.log.Warn("record analysis retry failed", "item_id", itemID, "error", failErr)
			}
			s.log.Warn("analyze video failed", "item_id", itemID, "error", err)
			s.events.Publish("analysis.failed", map[string]string{"item_id": itemID, "error": err.Error()})
		}
		return
	}
	value.ItemID = itemID
	value.Fingerprint = item.Fingerprint
	value.MediaFingerprint = media
	if latest := s.currentIndex(); latest != nil {
		current, ok := latest.Item(itemID)
		if !ok {
			_ = s.analysis.DeleteJob(ctx, itemID)
			return
		}
		if feature.MediaFingerprintOf(current) != media {
			return
		}
		value.Fingerprint = current.Fingerprint
	}
	if err := s.analysis.Save(ctx, value); err != nil {
		s.log.Warn("save video feature failed", "item_id", itemID, "error", err)
		return
	}
	if entryErr == nil {
		if err := entry.Save(ctx, preview); err != nil && ctx.Err() == nil {
			s.log.Warn("cache trickplay failed", "item_id", itemID, "error", err)
		}
	}
	if err := s.analysis.DeleteJob(ctx, itemID); err != nil {
		s.log.Warn("delete completed analysis job failed", "item_id", itemID, "error", err)
	}
	s.analysisDirty.Store(true)
	s.events.Publish("analysis.finished", map[string]string{"item_id": itemID})
}
