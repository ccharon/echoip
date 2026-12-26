package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ccharon/echoip/internal/maxmind"
	"github.com/ccharon/echoip/internal/server"
)

const testData = "../../internal/iputil/geo/testdata/"

// putDatabase moves a copy into place, the way the README describes.
func putDatabase(t *testing.T, name, path string) {
	t.Helper()
	b, err := os.ReadFile(testData + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func signalSelf(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
}

// startRun runs the service until the test ends and returns a function that
// waits for a status on /city, 0 for any, and returns the answer.
func startRun(t *testing.T, opts options) func(status int) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	opts.listen = l.Addr().String()
	_ = l.Close()

	done := make(chan error, 1)
	go func() { done <- run(&opts) }()
	t.Cleanup(func() {
		signalSelf(t, syscall.SIGTERM)
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("timed out waiting for the shutdown")
		}
	})

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	return func(status int) string {
		t.Helper()
		for range 200 {
			res, err := client.Get("http://" + opts.listen + "/city?ip=81.2.69.142")
			if err == nil {
				b, _ := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if status == 0 || res.StatusCode == status {
					return string(b)
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("no answer with status %d", status)
		return ""
	}
}

// The service starts without a database and loads it on SIGHUP.
func TestRunReloadsOnSignal(t *testing.T) {
	city := filepath.Join(t.TempDir(), "city.mmdb")
	waitFor := startRun(t, options{cityFile: city, cacheSize: 10})

	waitFor(http.StatusServiceUnavailable)
	putDatabase(t, "GeoLite2-City-Test.mmdb", city)
	signalSelf(t, syscall.SIGHUP)
	if body := waitFor(http.StatusOK); body != "London\n" {
		t.Errorf("got %q, want London", body)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// fakeMaxMind answers every request of the updater with the test database. The
// transport stays for all tests, because the updater may outlive run.
var fakeMaxMind = sync.OnceFunc(func() {
	db, err := os.ReadFile(testData + "GeoLite2-City-Test.mmdb")
	if err != nil {
		panic(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	header := &tar.Header{Name: "x/GeoLite2-City.mmdb", Mode: 0o644, Size: int64(len(db)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(header); err != nil {
		panic(err)
	}
	if _, err := tw.Write(db); err != nil {
		panic(err)
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		panic(err)
	}
	archive := buf.Bytes()

	http.DefaultTransport = roundTripper(func(r *http.Request) (*http.Response, error) {
		body := archive
		if r.URL.Query().Get("suffix") == "tar.gz.sha256" {
			body = fmt.Appendf(nil, "%x  x.tar.gz", sha256.Sum256(archive))
		}
		time.Sleep(100 * time.Millisecond)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Last-Modified": {"Tue, 02 Jan 2024 10:00:00 GMT"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    r,
		}, nil
	})
})

func setCredentials(t *testing.T) {
	t.Helper()
	t.Setenv(accountIDEnv, "1")
	t.Setenv(licenseKeyEnv, "key")
}

// The download comes before the listener, so the first answer has data.
func TestRunDownloadsMissingDatabase(t *testing.T) {
	fakeMaxMind()
	setCredentials(t)
	waitFor := startRun(t, options{cityFile: filepath.Join(t.TempDir(), "city.mmdb"), updateHours: 24})
	if body := waitFor(0); body != "London\n" {
		t.Errorf("got %q, want London", body)
	}
}

// A database that opens is served at once and checked in the background.
func TestRunChecksStaleDatabase(t *testing.T) {
	fakeMaxMind()
	setCredentials(t)
	city := filepath.Join(t.TempDir(), "city.mmdb")
	putDatabase(t, "GeoLite2-City-Test.mmdb", city)
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(city, past, past); err != nil {
		t.Fatal(err)
	}

	startRun(t, options{cityFile: city, updateHours: 24})(http.StatusOK)
	for range 200 {
		if _, err := os.Stat(city + ".last-modified"); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("expected a check in the background")
}

// Reloads wait for each other.
func TestReloaderRunsOneAtATime(t *testing.T) {
	var running, overlaps atomic.Int32
	reload := reloader(reloadFunc(func() error {
		if running.Add(1) > 1 {
			overlaps.Add(1)
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		return nil
	}), server.NewCache(0))

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _ = reload() })
	}
	wg.Wait()
	if got := overlaps.Load(); got != 0 {
		t.Errorf("%d reloads overlapped", got)
	}
}

type reloadFunc func() error

func (f reloadFunc) Reload() error { return f() }

func TestRunNeedsCredentials(t *testing.T) {
	t.Setenv(accountIDEnv, "")
	t.Setenv(licenseKeyEnv, "")
	err := run(&options{listen: "127.0.0.1:0", cityFile: "city.mmdb", updateHours: 24})
	if err == nil || !strings.Contains(err.Error(), accountIDEnv) {
		t.Errorf("got %v, want an error that names %s", err, accountIDEnv)
	}
}

func TestReloadOnSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	signals := make(chan os.Signal)
	reloads := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		reloadOnSignal(ctx, signals, func() error { reloads++; return errors.New("broken") })
	}()

	// A reload that fails does not stop the next one.
	for range 2 {
		select {
		case signals <- syscall.SIGHUP:
		case <-time.After(5 * time.Second):
			t.Fatal("the signal was not taken")
		}
	}
	cancel()
	<-done
	if reloads != 2 {
		t.Errorf("got %d reloads, want 2", reloads)
	}
}

// Retry-After needs the time of the next check.
func TestServerConfigNextCheck(t *testing.T) {
	enabled := &maxmind.Updater{AccountID: "1", LicenseKey: "k", Interval: time.Hour, Databases: editions("city.mmdb", "")}
	if serverConfig(&options{}, enabled).NextCheck == nil {
		t.Error("expected the next check with an updater")
	}
	if serverConfig(&options{}, &maxmind.Updater{}).NextCheck != nil {
		t.Error("expected no next check without an updater")
	}
}

type fakeDownloader struct {
	changed     bool
	err         error
	invalidated []string
	retries     int
}

func (f *fakeDownloader) Invalidate(edition string)            { f.invalidated = append(f.invalidated, edition) }
func (f *fakeDownloader) Update(context.Context) (bool, error) { return f.changed, f.err }
func (f *fakeDownloader) RetryReload()                         { f.retries++ }

func TestFetch(t *testing.T) {
	broken := errors.New("broken")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	tests := []struct {
		name             string
		ctx              context.Context
		updater          fakeDownloader
		reloadErr        error
		reloads, retries int
		logged           string
	}{
		{"new data", t.Context(), fakeDownloader{changed: true}, nil, 1, 0, ""},
		{"nothing new", t.Context(), fakeDownloader{}, nil, 0, 0, ""},
		{"partial failure", t.Context(), fakeDownloader{changed: true, err: broken}, nil, 1, 0, "GeoIP update failed"},
		{"failed reload", t.Context(), fakeDownloader{changed: true}, broken, 1, 1, "lookups are limited"},
		{"shutdown", cancelled, fakeDownloader{err: context.Canceled}, nil, 0, 0, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(previous) })

			reloads := 0
			fetch(tt.ctx, &tt.updater, []string{maxmind.EditionCity}, func() error { reloads++; return tt.reloadErr })
			if reloads != tt.reloads || tt.updater.retries != tt.retries {
				t.Errorf("got %d reloads and %d retries, want %d and %d", reloads, tt.updater.retries, tt.reloads, tt.retries)
			}
			if !slices.Equal(tt.updater.invalidated, []string{maxmind.EditionCity}) {
				t.Errorf("invalidated %v", tt.updater.invalidated)
			}
			if got := logged.String(); (tt.logged == "") != (got == "") || !strings.Contains(got, tt.logged) {
				t.Errorf("logged %q, want %q", got, tt.logged)
			}
		})
	}
}
