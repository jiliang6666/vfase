package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRequestBodyReadDeadlineDoesNotWaitForSlowJSON(t *testing.T) {
	previous := requestBodyReadTimeout
	requestBodyReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestBodyReadTimeout = previous })

	env := newTestEnv(t)
	address := strings.TrimPrefix(env.server.URL, "http://")
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(conn, "POST /api/v1/tokens HTTP/1.1\r\nHost: %s\r\n"+
		"Authorization: Bearer admin-token\r\nContent-Type: application/json\r\n"+
		"Content-Length: 100\r\nConnection: close\r\n\r\n{\"name\":", address)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("slow body response took %v", elapsed)
	}
	var envelope envelopeBody
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest || envelope.Code != CodeInvalidBody {
		t.Fatalf("slow body response = %d %s", resp.StatusCode, raw)
	}
}

func TestRequestBodyDeadlineSkipsStreamingMethods(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodDelete} {
		if requestHasBody(method) {
			t.Fatalf("%s should not receive a request-body deadline", method)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch} {
		if !requestHasBody(method) {
			t.Fatalf("%s should receive a request-body deadline", method)
		}
	}
}
