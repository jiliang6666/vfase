package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRunHTTPShutdownTimeoutReturnsFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()

	dataDir, root := setupServerDirs(t)
	configPath := writeServerConfig(t, dataDir, root, false)
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `"listen": "127.0.0.1:0"`, `"listen": "`+address+`"`, 1))
	if err := os.WriteFile(configPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	previous := shutdownTimeout
	shutdownTimeout = 150 * time.Millisecond
	t.Cleanup(func() { shutdownTimeout = previous })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"-config", configPath, "-log-level", "debug"}, &stdout, &stderr)
	}()

	base := "http://" + address
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := (&http.Client{Timeout: 100 * time.Millisecond}).Get(base + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}

	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET /api/v1/events?api_key=r HTTP/1.1\r\nHost: %s\r\n"+
		"Connection: keep-alive\r\n\r\n", address); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, base+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", resp.StatusCode)
	}

	cancel()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("shutdown timeout exit = %d, stderr = %s", code, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not respect shutdown timeout")
	}
	if !strings.Contains(stdout.String(), "graceful shutdown incomplete") {
		t.Fatalf("missing shutdown timeout log: %s", stdout.String())
	}
}
