package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListenAndServeShutsDown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() { done <- testServer().ListenAndServe(ctx, "127.0.0.1:0") }()

	// Give the listener a moment before asking it to stop.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the shutdown")
	}
}

// The page is built into the binary, so it is served without any file beside
// the executable.
func TestBrowserPage(t *testing.T) {
	s := httptest.NewServer(New(Config{}, &testDB{}, NewCache(0)).Handler())
	t.Cleanup(s.Close)

	out, status, err := httpGet(s.URL, "", "Mozilla/5.0")
	if err != nil {
		t.Fatal(err)
	}
	if status != 200 {
		t.Fatalf("expected 200, got %d", status)
	}
	if !strings.Contains(out, "<!DOCTYPE html>") {
		t.Errorf("expected the browser page, got %q", out)
	}
}

// The limit is maxHeaderBytes plus the 4 KiB net/http reads for its buffer, so
// a request is refused above 12 KiB rather than above 8.
func TestHeaderLimit(t *testing.T) {
	srv := New(Config{}, &testDB{}, NewCache(0))
	s := httptest.NewUnstartedServer(srv.Handler())
	s.Config.MaxHeaderBytes = maxHeaderBytes
	s.Start()
	defer s.Close()

	status := func(size int) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, s.URL+"/ip", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Filler", strings.Repeat("a", size))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}

	if got := status(maxHeaderBytes); got != 200 {
		t.Errorf("Expected a header of %d bytes to pass, got %d", maxHeaderBytes, got)
	}
	if got := status(maxHeaderBytes + 8<<10); got != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("Expected 431 for an oversized header, got %d", got)
	}
}

// The limits keep a stalled client from holding a connection.
func TestHTTPServerLimits(t *testing.T) {
	srv := testServer().httpServer("127.0.0.1:0")
	if srv.MaxHeaderBytes != 8<<10 {
		t.Errorf("MaxHeaderBytes = %d", srv.MaxHeaderBytes)
	}
	for name, tt := range map[string]struct{ got, want time.Duration }{
		"ReadHeaderTimeout": {srv.ReadHeaderTimeout, 10 * time.Second},
		"ReadTimeout":       {srv.ReadTimeout, 30 * time.Second},
		"WriteTimeout":      {srv.WriteTimeout, 30 * time.Second},
		"IdleTimeout":       {srv.IdleTimeout, 120 * time.Second},
	} {
		if tt.got != tt.want {
			t.Errorf("%s = %s, want %s", name, tt.got, tt.want)
		}
	}
	if got := cap(testServer().lookups); got != 64 {
		t.Errorf("got %d reverse lookups at once, want 64", got)
	}
}

// The listener itself has the limits, not only the configuration.
func TestListenAndServeLimitsHeaders(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- testServer().ListenAndServe(ctx, addr) }()
	defer func() { cancel(); <-done }()

	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/ip", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Filler", strings.Repeat("a", maxHeaderBytes+8<<10))
	for range 100 {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Errorf("got status %d, want 431", res.StatusCode)
		}
		return
	}
	t.Fatal("the server did not answer")
}
