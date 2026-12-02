package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Event 是一条 SSE 事件。
type Event struct {
	// ID 是单调递增的事件序号，用于 Last-Event-ID 重放。
	ID int64
	// Type 是事件类型，如 scan.progress、scan.finished、analysis.finished。
	Type string
	// Data 是事件负载，最终编码为 SSE data 字段。
	Data interface{}
}

const eventRingSize = 1000

// EventHub 向所有 SSE 订阅者广播事件，并保留最近 1000 条用于断线重放。
type EventHub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
	// ring 保留最近事件，供断线客户端按 Last-Event-ID 补齐。
	ring   []Event
	nextID int64
}

// NewEventHub 创建一个事件中心。
func NewEventHub() *EventHub {
	return &EventHub{subs: make(map[chan Event]struct{})}
}

// Publish 广播事件并写入重放环形缓冲。
//
// 订阅者通道满时丢弃该事件，不阻塞扫描或分析主流程；客户端可凭事件 ID 重放。
func (h *EventHub) Publish(eventType string, data interface{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextID++
	event := Event{ID: h.nextID, Type: eventType, Data: data}
	h.ring = append(h.ring, event)
	if len(h.ring) > eventRingSize {
		h.ring = h.ring[len(h.ring)-eventRingSize:]
	}
	for ch := range h.subs {
		select {
		case ch <- event:
		default:
			// 慢客户端丢弃事件，靠 Last-Event-ID 重放补齐。
		}
	}
}

// Subscribe 注册事件订阅者，返回事件通道与取消函数。
//
// 取消函数可重复调用；第二次调用不会重复关闭通道。
func (h *EventHub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	cancel := func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
	return ch, cancel
}

// Since 返回 ID 大于 lastID 的保留事件。
func (h *EventHub) Since(lastID int64) []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Event
	for _, event := range h.ring {
		if event.ID > lastID {
			out = append(out, event)
		}
	}
	return out
}

// handleEvents 处理 GET /api/v1/events。
//
// 权限：read。响应为 text/event-stream：先重放 Last-Event-ID 之后的事件，
// 再持续推送新事件，并每 15 秒发送一次 keepalive 注释行。
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		respondError(w, CodeInternal)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	var lastID int64
	if value := r.Header.Get("Last-Event-ID"); value != "" {
		lastID, _ = strconv.ParseInt(value, 10, 64)
	}
	ch, cancel := s.events.Subscribe()
	defer cancel()

	for _, event := range s.events.Since(lastID) {
		writeEvent(w, event)
	}
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case event, ok := <-ch:
			if !ok {
				return
			}
			writeEvent(w, event)
			flusher.Flush()
		case <-heartbeat.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

// writeEvent 按 SSE 格式写入事件；负载无法序列化时跳过该事件。
func writeEvent(w http.ResponseWriter, event Event) {
	payload, err := json.Marshal(event.Data)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.ID, event.Type, payload)
}
