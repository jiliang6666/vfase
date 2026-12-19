package api

import (
	"math"
	"net/http"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const maxTrackedMetricRoutes = 200

// latencyBucketsMS defines logarithmic upper bounds in milliseconds for HDR-style
// histogram quantile estimation with zero per-request heap allocations.
var latencyBucketsMS = [...]float64{
	0.5, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1000, 2000, 5000, 10000,
}

type routeMetricStats struct {
	route   string
	count   uint64
	errors  uint64
	sumNS   int64
	buckets [len(latencyBucketsMS) + 1]uint64
}

type apiMetrics struct {
	inFlight     atomic.Int64
	total        atomic.Uint64
	errors       atomic.Uint64
	status2xx    atomic.Uint64
	status3xx    atomic.Uint64
	status4xx    atomic.Uint64
	status5xx    atomic.Uint64
	latencySumNS atomic.Int64

	mu      sync.Mutex
	buckets [len(latencyBucketsMS) + 1]uint64
	routes  map[string]*routeMetricStats
}

func newAPIMetrics() *apiMetrics {
	return &apiMetrics{
		routes: make(map[string]*routeMetricStats, 64),
	}
}

func latencyBucketIndex(ms float64) int {
	for i, bound := range latencyBucketsMS {
		if ms <= bound {
			return i
		}
	}
	return len(latencyBucketsMS)
}

func histogramQuantileMS(buckets []uint64, total uint64, q float64) float64 {
	if total == 0 || len(buckets) == 0 {
		return 0
	}
	target := uint64(math.Ceil(float64(total) * q))
	if target < 1 {
		target = 1
	}
	var seen uint64
	for idx, count := range buckets {
		seen += count
		if seen >= target {
			if idx < len(latencyBucketsMS) {
				return latencyBucketsMS[idx]
			}
			return latencyBucketsMS[len(latencyBucketsMS)-1]
		}
	}
	return latencyBucketsMS[len(latencyBucketsMS)-1]
}

func (m *apiMetrics) record(route string, status int, elapsed time.Duration) {
	if m == nil {
		return
	}
	m.total.Add(1)
	if status >= 400 {
		m.errors.Add(1)
	}
	switch status / 100 {
	case 2:
		m.status2xx.Add(1)
	case 3:
		m.status3xx.Add(1)
	case 4:
		m.status4xx.Add(1)
	case 5:
		m.status5xx.Add(1)
	}
	ns := elapsed.Nanoseconds()
	if ns < 0 {
		ns = 0
	}
	m.latencySumNS.Add(ns)
	ms := float64(ns) / float64(time.Millisecond)
	bucket := latencyBucketIndex(ms)

	if route == "" {
		route = "<unmatched>"
	}

	m.mu.Lock()
	m.buckets[bucket]++
	if m.routes == nil {
		m.routes = make(map[string]*routeMetricStats, 64)
	}
	entry, ok := m.routes[route]
	if !ok {
		if len(m.routes) >= maxTrackedMetricRoutes {
			route = "<other>"
			entry = m.routes[route]
		}
		if entry == nil {
			entry = &routeMetricStats{route: route}
			m.routes[route] = entry
		}
	}
	entry.count++
	if status >= 400 {
		entry.errors++
	}
	entry.sumNS += ns
	entry.buckets[bucket]++
	m.mu.Unlock()
}

type metricsResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *metricsResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *metricsResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *metricsResponseWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *metricsResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type routeMetricView struct {
	Route  string  `json:"route"`
	Count  uint64  `json:"count"`
	Errors uint64  `json:"errors"`
	AvgMS  float64 `json:"avg_ms"`
	P95MS  float64 `json:"p95_ms"`
}

// handleMetrics handles GET /api/v1/metrics (F7.3 telemetry endpoint).
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	var total, errs, s2xx, s3xx, s4xx, s5xx uint64
	var inFlight, sumNS int64
	var buckets [len(latencyBucketsMS) + 1]uint64
	var routeViews []routeMetricView

	if s.metrics != nil {
		total = s.metrics.total.Load()
		errs = s.metrics.errors.Load()
		s2xx = s.metrics.status2xx.Load()
		s3xx = s.metrics.status3xx.Load()
		s4xx = s.metrics.status4xx.Load()
		s5xx = s.metrics.status5xx.Load()
		inFlight = s.metrics.inFlight.Load()
		sumNS = s.metrics.latencySumNS.Load()

		s.metrics.mu.Lock()
		buckets = s.metrics.buckets
		routeViews = make([]routeMetricView, 0, len(s.metrics.routes))
		for _, entry := range s.metrics.routes {
			avg := 0.0
			if entry.count > 0 {
				avg = math.Round((float64(entry.sumNS)/float64(entry.count)/float64(time.Millisecond))*100) / 100
			}
			routeViews = append(routeViews, routeMetricView{
				Route:  entry.route,
				Count:  entry.count,
				Errors: entry.errors,
				AvgMS:  avg,
				P95MS:  histogramQuantileMS(entry.buckets[:], entry.count, 0.95),
			})
		}
		s.metrics.mu.Unlock()
	}

	sort.Slice(routeViews, func(i, j int) bool {
		if routeViews[i].Count != routeViews[j].Count {
			return routeViews[i].Count > routeViews[j].Count
		}
		return routeViews[i].Route < routeViews[j].Route
	})
	if len(routeViews) > 15 {
		routeViews = routeViews[:15]
	}

	avgMS := 0.0
	if total > 0 {
		avgMS = math.Round((float64(sumNS)/float64(total)/float64(time.Millisecond))*100) / 100
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	thumbStats := s.thumbnails.Stats()
	indexStats := map[string]int{"items": 0, "people": 0, "analyzed": 0, "libraries": 0}
	if ix := s.currentIndex(); ix != nil {
		st := ix.Stats()
		indexStats["items"] = st.Items
		indexStats["people"] = st.People
		indexStats["analyzed"] = st.Analyzed
		indexStats["libraries"] = st.Libraries
	}

	respondOK(w, map[string]any{
		"uptime_seconds": max(int64(0), int64(time.Since(s.started).Seconds())),
		"in_flight":      inFlight,
		"total_requests": total,
		"error_requests": errs,
		"status_counts": map[string]uint64{
			"2xx": s2xx,
			"3xx": s3xx,
			"4xx": s4xx,
			"5xx": s5xx,
		},
		"latency_ms": map[string]any{
			"avg": avgMS,
			"p50": histogramQuantileMS(buckets[:], total, 0.50),
			"p95": histogramQuantileMS(buckets[:], total, 0.95),
			"p99": histogramQuantileMS(buckets[:], total, 0.99),
		},
		"top_routes": routeViews,
		"cache": map[string]any{
			"thumbnails": thumbStats,
		},
		"index": indexStats,
		"runtime": map[string]any{
			"goroutines":       runtime.NumGoroutine(),
			"heap_alloc_bytes": mem.HeapAlloc,
			"sys_bytes":        mem.Sys,
			"num_gc":           mem.NumGC,
		},
	})
}
