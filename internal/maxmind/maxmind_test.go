package maxmind

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// archive builds a tar.gz laid out like a GeoLite2 download, where the
// database sits in a directory named after the edition and its build date.
func archive(t *testing.T, entries map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for name, content := range entries {
		header := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// editionArchive builds the archive the download endpoint would serve for an
// edition. It is deterministic, so its checksum is stable across requests.
func editionArchive(t *testing.T, edition string) []byte {
	t.Helper()
	return archive(t, map[string]string{
		edition + "_20240101/" + edition + ".mmdb": edition + " data",
	})
}

// requestedEdition reads the edition from the path, which is where the
// download endpoint carries it.
func requestedEdition(r *http.Request) string {
	return strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/download")
}

// isChecksum reports whether the request asks for the checksum rather than the
// archive.
func isChecksum(r *http.Request) bool {
	return r.URL.Query().Get("suffix") == "tar.gz.sha256"
}

func writeChecksum(w http.ResponseWriter, edition string, data []byte) {
	_, _ = fmt.Fprintf(w, "%x  %s_20240101.tar.gz\n", sha256.Sum256(data), edition)
}

// serveMaxmind answers like the download endpoint, with the archive and the
// checksum that belongs to it.
func serveMaxmind(t *testing.T) http.HandlerFunc {
	t.Helper()

	archives := map[string][]byte{
		EditionASN:  editionArchive(t, EditionASN),
		EditionCity: editionArchive(t, EditionCity),
	}

	return func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data, ok := archives[edition]
		if !ok {
			http.Error(w, "unknown edition", http.StatusNotFound)
			return
		}
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		_, _ = w.Write(data)
	}
}

func TestExtract(t *testing.T) {
	data := archive(t, map[string]string{
		"GeoLite2-ASN_20240101/COPYRIGHT.txt":     "copyright",
		"GeoLite2-ASN_20240101/GeoLite2-ASN.mmdb": "database",
	})

	path := filepath.Join(t.TempDir(), "sub", "GeoLite2-ASN.mmdb")
	tmp, err := extract(bytes.NewReader(data), "GeoLite2-ASN.mmdb", path)
	if err != nil {
		t.Fatal(err)
	}

	// extract stops short of putting the file in place.
	if _, err := os.Stat(path); err == nil {
		t.Error("expected the database to stay in its temporary file")
	}

	got, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if want := "database"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestUpdateLeavesNoTempFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(serveMaxmind(t)))
	defer srv.Close()

	dir := t.TempDir()
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(dir, "GeoLite2-ASN.mmdb")},
	}

	if _, err := u.Update(t.Context()); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "GeoLite2-ASN.mmdb" {
		t.Errorf("unexpected directory contents: %v", entries)
	}
}

func TestExtractMissingDatabase(t *testing.T) {
	data := archive(t, map[string]string{"x/COPYRIGHT.txt": "copyright"})

	_, err := extract(bytes.NewReader(data), "GeoLite2-ASN.mmdb", filepath.Join(t.TempDir(), "db.mmdb"))
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "not found in archive") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestUpdate(t *testing.T) {
	var gotQuery []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		id, key, _ := r.BasicAuth()
		gotQuery = append(gotQuery, edition+"|"+id+":"+key+"|"+r.URL.Query().Get("suffix"))
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	dir := t.TempDir()
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases: map[string]string{
			"GeoLite2-City": filepath.Join(dir, "GeoLite2-City.mmdb"),
			"GeoLite2-ASN":  filepath.Join(dir, "GeoLite2-ASN.mmdb"),
		},
	}

	changed, err := u.Update(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("expected the databases to be reported as changed")
	}

	// Editions are requested in a stable order.
	want := []string{"GeoLite2-ASN|12345:secret|tar.gz", "GeoLite2-City|12345:secret|tar.gz"}
	if len(gotQuery) != len(want) {
		t.Fatalf("got %v, want %v", gotQuery, want)
	}
	for i := range want {
		if gotQuery[i] != want[i] {
			t.Errorf("request %d: got %q, want %q", i, gotQuery[i], want[i])
		}
	}

	for edition, path := range u.Databases {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := edition + " data"; string(got) != want {
			t.Errorf("%s: got %q, want %q", edition, got, want)
		}
	}
}

func TestUpdateKeepsExistingDatabaseOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte("old database"), 0o644); err != nil {
		t.Fatal(err)
	}

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{"GeoLite2-ASN": path},
	}

	_, err := u.Update(t.Context())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks the license key: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "old database"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestUpdateErrorHidesLicenseKey(t *testing.T) {
	// A closed server makes the transport fail, which is the case where the
	// request URL reaches the error message.
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	u := &Updater{
		endpoint:   url,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{"GeoLite2-ASN": filepath.Join(t.TempDir(), "db.mmdb")},
	}

	_, err := u.Update(t.Context())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks the license key: %v", err)
	}
}

func TestStale(t *testing.T) {
	dir := t.TempDir()
	fresh := filepath.Join(dir, "fresh.mmdb")
	if err := os.WriteFile(fresh, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}

	old := filepath.Join(dir, "old.mmdb")
	if err := os.WriteFile(old, []byte("db"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	var tests = []struct {
		name      string
		databases map[string]string
		want      bool
	}{
		{"fresh", map[string]string{"a": fresh}, false},
		{"missing", map[string]string{"a": filepath.Join(dir, "absent.mmdb")}, true},
		{"expired", map[string]string{"a": old}, true},
		{"one expired", map[string]string{"a": fresh, "b": old}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := &Updater{Interval: 24 * time.Hour, Databases: tt.databases}
			if got := u.Stale(); got != tt.want {
				t.Errorf("got %t, want %t", got, tt.want)
			}
		})
	}
}

func TestEnabled(t *testing.T) {
	databases := map[string]string{"GeoLite2-ASN": "db.mmdb"}

	var tests = []struct {
		name string
		u    *Updater
		want bool
	}{
		{"complete", &Updater{AccountID: "1", LicenseKey: "k", Interval: time.Hour, Databases: databases}, true},
		{"no account", &Updater{LicenseKey: "k", Interval: time.Hour, Databases: databases}, false},
		{"no key", &Updater{AccountID: "1", Interval: time.Hour, Databases: databases}, false},
		{"no interval", &Updater{AccountID: "1", LicenseKey: "k", Databases: databases}, false},
		{"no databases", &Updater{AccountID: "1", LicenseKey: "k", Interval: time.Hour}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.u.Enabled(); got != tt.want {
				t.Errorf("got %t, want %t", got, tt.want)
			}
		})
	}
}

func TestRetryDelay(t *testing.T) {
	tests := []struct {
		interval time.Duration
		want     time.Duration
	}{
		{336 * time.Hour, retryInterval},
		{time.Minute, time.Minute},
	}

	for _, tt := range tests {
		u := Updater{Interval: tt.interval}
		if got := u.retryDelay(); got != tt.want {
			t.Errorf("Expected %s for interval %s, got %s", tt.want, tt.interval, got)
		}
	}
}

func TestRunRetriesAfterFailedDownload(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		if attempts.Add(1) == 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   10 * time.Millisecond,
		Databases:  map[string]string{"GeoLite2-ASN": filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	updated := make(chan struct{}, 1)
	go u.Run(ctx, func() error {
		select {
		case updated <- struct{}{}:
		default:
		}
		return nil
	})

	select {
	case <-updated:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a successful refresh")
	}

	if got := attempts.Load(); got < 2 {
		t.Errorf("expected a retry after the failed download, got %d attempts", got)
	}
}

func TestExtractRejectsOversizedDatabase(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// A header that claims more than the limit, without writing that much.
	if err := tw.WriteHeader(&tar.Header{
		Name:     "GeoLite2-ASN_20240101/GeoLite2-ASN.mmdb",
		Typeflag: tar.TypeReg,
		Size:     maxDatabaseSize + 1,
		Mode:     0o644,
	}); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	_, err := extract(&buf, "GeoLite2-ASN.mmdb", path)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "limit") {
		t.Errorf("expected the error to name the limit, got %q", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("expected no database to be written")
	}
}

func TestNextRefreshCountsFromDatabaseAge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "GeoLite2-ASN.mmdb")
	u := &Updater{
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   14 * 24 * time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	// A missing database is due right away, bounded by the retry delay.
	if got := u.nextRefresh(); got != u.retryDelay() {
		t.Errorf("missing database: got %s, want %s", got, u.retryDelay())
	}

	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		age  time.Duration
		want time.Duration
	}{
		{0, 14 * 24 * time.Hour},
		{13 * 24 * time.Hour, 24 * time.Hour},
		{14 * 24 * time.Hour, retryInterval},
		{30 * 24 * time.Hour, retryInterval},
	}

	for _, tt := range tests {
		written := time.Now().Add(-tt.age)
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		got := u.nextRefresh()
		// The age is measured against time.Now, so allow for the test running.
		if diff := got - tt.want; diff > time.Minute || diff < -time.Minute {
			t.Errorf("age %s: got %s, want %s", tt.age, got, tt.want)
		}
	}
}

func TestRunStopsWhenNotScheduled(t *testing.T) {
	tests := []struct {
		name string
		u    *Updater
	}{
		{"no interval", &Updater{AccountID: "12345", LicenseKey: "secret", Databases: map[string]string{EditionASN: "unused"}}},
		{"no databases", &Updater{AccountID: "12345", LicenseKey: "secret", Interval: time.Hour}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan struct{})
			go func() {
				tt.u.Run(t.Context(), func() error { return nil })
				close(done)
			}()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return")
			}
		})
	}
}

func TestRunRefreshesRepeatedly(t *testing.T) {
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		downloads.Add(1)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   20 * time.Millisecond,
		Databases:  map[string]string{EditionASN: filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	reloads := make(chan struct{}, 8)
	go u.Run(ctx, func() error {
		select {
		case reloads <- struct{}{}:
		default:
		}
		return nil
	})

	// Three refreshes prove the timer is armed again after each one.
	for i := range 3 {
		select {
		case <-reloads:
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for refresh %d", i+1)
		}
	}

	if got := downloads.Load(); got < 3 {
		t.Errorf("expected at least 3 downloads, got %d", got)
	}
}

const buildDate = "Tue, 02 Jan 2024 10:00:00 GMT"

// The condition is the date the server gave, whatever the time of the check.
func TestUpdateSendsConditionalRequest(t *testing.T) {
	var gotCondition string
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		if served.Add(1) > 1 {
			gotCondition = r.Header.Get("If-Modified-Since")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Last-Modified", buildDate)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	// The first request has nothing to compare against.
	changed, err := u.Update(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("expected the first update to report a change")
	}

	written, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	changed, err = u.Update(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("expected an unchanged database to report no change")
	}
	if gotCondition != buildDate {
		t.Errorf("If-Modified-Since: got %q, want %q", gotCondition, buildDate)
	}

	// A 304 still marks the file as checked, so the next refresh is a full
	// interval away.
	checked, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !checked.ModTime().After(written.ModTime()) {
		t.Error("expected the modification time to move forward after a 304")
	}
	if got := u.nextRefresh(); got < 59*time.Minute {
		t.Errorf("expected a refresh about an interval away, got %s", got)
	}
}

func TestRunSkipsReloadWhenUnchanged(t *testing.T) {
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		if served.Add(1) > 1 {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   20 * time.Millisecond,
		Databases:  map[string]string{EditionASN: filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var reloads atomic.Int32
	go u.Run(ctx, func() error {
		reloads.Add(1)
		return nil
	})

	// Wait for several checks, of which only the first brings data.
	deadline := time.After(10 * time.Second)
	for served.Load() < 4 {
		select {
		case <-deadline:
			t.Fatalf("timed out after %d requests", served.Load())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	cancel()

	if got := reloads.Load(); got != 1 {
		t.Errorf("expected exactly one reload, got %d", got)
	}
}

func TestUpdateRejectsWrongChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		if isChecksum(r) {
			// A checksum for a different archive than the one served.
			writeChecksum(w, edition, []byte("something else"))
			return
		}
		_, _ = w.Write(editionArchive(t, edition))
	}))
	defer srv.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "GeoLite2-ASN.mmdb")
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	changed, err := u.Update(t.Context())
	if err == nil {
		t.Fatal("expected error")
	}
	if changed {
		t.Error("expected no change to be reported")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("unexpected error: %v", err)
	}

	// Nothing of the rejected archive is left behind.
	if _, err := os.Stat(path); err == nil {
		t.Error("expected no database to be written")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("expected an empty directory, got %v", entries)
	}
}

func TestUpdateKeepsDatabaseOnWrongChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		if isChecksum(r) {
			writeChecksum(w, edition, []byte("something else"))
			return
		}
		_, _ = w.Write(editionArchive(t, edition))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte("old database"), 0o644); err != nil {
		t.Fatal(err)
	}

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	if _, err := u.Update(t.Context()); err == nil {
		t.Fatal("expected error")
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "old database"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestChecksumErrorHidesLicenseKey(t *testing.T) {
	// A checksum request that cannot be made at all, so the error carries the
	// request URL unless it is stripped.
	u := &Updater{endpoint: "http://127.0.0.1:1", AccountID: "12345",
		LicenseKey: "super-secret", Interval: time.Hour}

	err := u.verify(t.Context(), EditionASN, []byte{1, 2, 3})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Errorf("error leaks the license key: %v", err)
	}
}

// The credentials and the signed URL a redirect leads to must not travel in
// plain text, so a redirect that changes the scheme is refused.
func TestUpdateRefusesSchemeChange(t *testing.T) {
	// A working https target, so the refusal is about the scheme and not about
	// the certificate.
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	u := &Updater{
		endpoint:   redirect.URL,
		AccountID:  "12345",
		LicenseKey: "super-secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(t.TempDir(), "db.mmdb")},
	}
	_, err := u.Update(t.Context())
	if err == nil {
		t.Fatal("expected the redirect to be refused")
	}
	if !strings.Contains(err.Error(), "refusing redirect") {
		t.Errorf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Errorf("error leaks the license key: %v", err)
	}
}

// A redirect that keeps the scheme is followed, so the check does not break an
// ordinary move of the endpoint.
func TestUpdateFollowsSameSchemeRedirect(t *testing.T) {
	archive := archive(t, map[string]string{"GeoLite2-ASN_20240101/GeoLite2-ASN.mmdb": "payload"})
	sum := sha256.Sum256(archive)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("suffix") == "tar.gz.sha256" {
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  GeoLite2-ASN.tar.gz"))
			return
		}
		_, _ = w.Write(archive)
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	defer redirect.Close()
	path := filepath.Join(t.TempDir(), "db.mmdb")
	u := &Updater{
		endpoint:   redirect.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}
	updated, err := u.Update(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !updated {
		t.Error("expected the database to be written")
	}
}

// The credentials belong in a header, so no URL a log or an error carries can
// hold them.
func TestRequestUsesBasicAuth(t *testing.T) {
	u := &Updater{AccountID: "12345", LicenseKey: "secret"}

	req, err := u.request(t.Context(), EditionASN, "tar.gz")
	if err != nil {
		t.Fatal(err)
	}

	id, key, ok := req.BasicAuth()
	if !ok {
		t.Fatal("expected basic auth to be set")
	}
	if id != "12345" || key != "secret" {
		t.Errorf("got %q:%q, want 12345:secret", id, key)
	}
	if got := req.URL.String(); !strings.HasSuffix(got, "/GeoLite2-ASN/download?suffix=tar.gz") {
		t.Errorf("unexpected URL: %s", got)
	}
	if strings.Contains(req.URL.String(), "secret") || strings.Contains(req.URL.String(), "12345") {
		t.Errorf("credentials leak into the URL: %s", req.URL)
	}
}

func TestRefreshLoadsWhatWasDownloadedBeforeAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		if edition == EditionCity {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	dir := t.TempDir()
	asnPath := filepath.Join(dir, "GeoLite2-ASN.mmdb")
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases: map[string]string{
			EditionASN:  asnPath,
			EditionCity: filepath.Join(dir, "GeoLite2-City.mmdb"),
		},
	}

	// The editions are downloaded in sorted order, so ASN is in place when
	// City fails.
	reloads := 0
	ok := u.refresh(t.Context(), func() error {
		reloads++
		return nil
	})

	if reloads != 1 {
		t.Errorf("expected the ASN database to be loaded, got %d reloads", reloads)
	}
	if _, err := os.Stat(asnPath); err != nil {
		t.Errorf("expected the ASN database on disk: %v", err)
	}
	if ok {
		t.Error("expected the check to count as failed")
	}
}

// ASN is fetched first, and its failure must not keep the city database away.
func TestUpdateFetchesTheOthersAfterAnError(t *testing.T) {
	serve := serveMaxmind(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestedEdition(r) == EditionASN {
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		serve(w, r)
	}))
	defer srv.Close()

	dir := t.TempDir()
	city := filepath.Join(dir, "GeoLite2-City.mmdb")
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases: map[string]string{
			EditionASN:  filepath.Join(dir, "GeoLite2-ASN.mmdb"),
			EditionCity: city,
		},
	}

	changed, err := u.Update(t.Context())
	if err == nil || !strings.Contains(err.Error(), EditionASN) {
		t.Errorf("expected an error naming %s, got %v", EditionASN, err)
	}
	if !changed {
		t.Error("expected the city database to be reported as changed")
	}
	if _, err := os.Stat(city); err != nil {
		t.Errorf("expected the city database to be downloaded: %v", err)
	}
}

// A shutdown during one download does not start the next, and the check does
// not pass for a complete one.
func TestUpdateStopsOnShutdown(t *testing.T) {
	for _, during := range []string{"download", "sync"} {
		t.Run(during, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var cityRequests atomic.Int32
			serve := serveMaxmind(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requestedEdition(r) == EditionCity {
					cityRequests.Add(1)
				}
				if during == "download" {
					cancel()
				}
				serve(w, r)
			}))
			defer srv.Close()

			dir := t.TempDir()
			defer func(orig func(*os.File) error) { fsync = orig }(fsync)
			fsync = func(f *os.File) error {
				if f.Name() == dir {
					cancel()
				}
				return f.Sync()
			}

			u := &Updater{
				endpoint:   srv.URL,
				AccountID:  "12345",
				LicenseKey: "secret",
				Interval:   time.Hour,
				Databases: map[string]string{
					EditionASN:  filepath.Join(dir, "GeoLite2-ASN.mmdb"),
					EditionCity: filepath.Join(dir, "GeoLite2-City.mmdb"),
				},
			}

			changed, err := u.Update(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("expected context.Canceled, got %v", err)
			}
			if err != nil && strings.Contains(err.Error(), EditionCity) {
				t.Errorf("expected no attempt at %s, got %v", EditionCity, err)
			}
			// The sync comes after the rename, so the ASN file is new by then.
			if want := during == "sync"; changed != want {
				t.Errorf("changed = %t, want %t", changed, want)
			}
			if n := cityRequests.Load(); n != 0 {
				t.Errorf("expected no request for %s, got %d", EditionCity, n)
			}
		})
	}
}

// Every edition that failed is named, so the log does not hide one.
func TestUpdateReportsEveryError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	dir := t.TempDir()
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases: map[string]string{
			EditionASN:  filepath.Join(dir, "GeoLite2-ASN.mmdb"),
			EditionCity: filepath.Join(dir, "GeoLite2-City.mmdb"),
		},
	}

	changed, err := u.Update(t.Context())
	if changed {
		t.Error("expected no change")
	}
	for _, edition := range []string{EditionASN, EditionCity} {
		if err == nil || !strings.Contains(err.Error(), edition) {
			t.Errorf("expected an error naming %s, got %v", edition, err)
		}
	}
}

// The new file is in place when the sync of its directory fails. The next check
// gets 304 for it, so it has to be loaded now.
func TestRefreshLoadsDatabaseWhenDirectorySyncFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(serveMaxmind(t)))
	defer srv.Close()

	dir := t.TempDir()
	defer func(orig func(*os.File) error) { fsync = orig }(fsync)
	fsync = func(f *os.File) error {
		if f.Name() == dir {
			return errors.New("sync not supported")
		}
		return f.Sync()
	}

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(dir, "GeoLite2-ASN.mmdb")},
	}

	reloads := 0
	if u.refresh(t.Context(), func() error { reloads++; return nil }) {
		t.Error("expected the failed sync to count as a failed check")
	}
	if reloads != 1 {
		t.Errorf("expected the new database to be loaded once, got %d reloads", reloads)
	}
}

func TestRefreshFailsWhenReloadFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(serveMaxmind(t)))
	defer srv.Close()

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")},
	}

	// The download succeeds and the reload does not, which is a failed check.
	ok := u.refresh(t.Context(), func() error {
		return errors.New("broken database")
	})

	if ok {
		t.Error("expected the check to count as failed")
	}
}

// A reload that failed after a download is tried again on the next check,
// although MaxMind answers 304 for the file that is already on disk.
func TestRefreshRetriesFailedReload(t *testing.T) {
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		if served.Add(1) > 1 {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")},
	}

	reloads := 0
	reload := func(err error) func() error {
		return func() error {
			reloads++
			return err
		}
	}

	if u.refresh(t.Context(), reload(errors.New("too many open files"))) {
		t.Error("expected the failed reload to fail the check")
	}
	if !u.refresh(t.Context(), reload(nil)) {
		t.Error("expected the retried reload to succeed")
	}
	if !u.refresh(t.Context(), reload(nil)) {
		t.Error("expected the unchanged check to succeed")
	}
	if served.Load() != 3 {
		t.Errorf("expected 3 downloads, got %d", served.Load())
	}
	if reloads != 2 {
		t.Errorf("expected the reload once more after the failure and not after that, got %d reloads", reloads)
	}
}

func TestRefreshRetriesSoonerAfterAFailedCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()

	// The database is present and current, so the age alone would put the next
	// check a whole interval away. The failed request has to pull it closer.
	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	ok := u.refresh(t.Context(), func() error {
		t.Error("expected no reload after a failed download")
		return nil
	})
	if ok {
		t.Fatal("expected the check to count as failed")
	}

	if want := u.retryDelay(); u.wait(afterFailure(0)) != want {
		t.Errorf("expected a retry after %s, got %s", want, u.wait(afterFailure(0)))
	}
}

// Two retries, then a whole interval, then a new round of retries.
func TestWaitAfterFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := &Updater{Interval: 24 * time.Hour, Databases: map[string]string{EditionASN: path}}

	want := []time.Duration{retryInterval, retryInterval, 24 * time.Hour, retryInterval, retryInterval, 24 * time.Hour}
	failures := 0
	for i, w := range want {
		failures = afterFailure(failures)
		if got := u.wait(failures); got != w {
			t.Errorf("failure %d: got %s, want %s", i+1, got, w)
		}
	}

	// A success counts from the age of the databases again.
	if got := u.wait(0); got < 23*time.Hour {
		t.Errorf("after a success: got %s, want about %s", got, u.Interval)
	}
}

// An Update that failed before Run counts as the first failed check, so the
// next attempt follows the retry schedule rather than coming at once.
func TestNextCheck(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   24 * time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")},
	}
	if !u.NextCheck().IsZero() {
		t.Fatal("expected no next check before Run")
	}
	if _, err := u.Update(t.Context()); err == nil {
		t.Fatal("expected the update to fail")
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		u.Run(ctx, func() error { return nil })
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for u.NextCheck().IsZero() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := time.Until(u.NextCheck()); got < retryInterval-time.Minute || got > retryInterval {
		t.Errorf("expected the next check in about %s, got %s", retryInterval, got)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("expected only the request of the failed Update, got %d", got)
	}

	cancel()
	<-done
	if !u.NextCheck().IsZero() {
		t.Error("expected no next check after Run returned")
	}
}

// A reload that failed before Run is retried on the retry schedule, although
// the file it could not load is fresh.
func TestRunRetriesReloadThatFailedBeforeIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte("fresh"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := &Updater{Interval: 24 * time.Hour, Databases: map[string]string{EditionASN: path}}
	u.RetryReload()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		u.Run(ctx, func() error { return nil })
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for u.NextCheck().IsZero() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := time.Until(u.NextCheck()); got < retryInterval-time.Minute || got > retryInterval {
		t.Errorf("expected the next check in about %s, got %s", retryInterval, got)
	}

	cancel()
	<-done
}

// Old databases that still open do not hold up the start, so Run has to check
// them at once instead of after a retry delay.
func TestRunChecksStaleDatabasesRightAway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(serveMaxmind(t)))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte("old database"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   24 * time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	updated := make(chan struct{}, 1)
	go u.Run(ctx, func() error {
		updated <- struct{}{}
		return nil
	})

	select {
	case <-updated:
	case <-time.After(10 * time.Second):
		t.Fatal("expected the stale database to be checked right away")
	}
}

// A file that is there but does not open may carry a fresh modification time,
// so a conditional request would get 304 and leave it broken.
func TestUpdateRefetchesInvalidatedDatabase(t *testing.T) {
	var conditions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		edition := requestedEdition(r)
		data := editionArchive(t, edition)
		if isChecksum(r) {
			writeChecksum(w, edition, data)
			return
		}
		conditions = append(conditions, r.Header.Get("If-Modified-Since"))
		w.Header().Set("Last-Modified", buildDate)
		if r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}

	if err := writeLastModified(path, buildDate); err != nil {
		t.Fatal(err)
	}
	if u.Stale() {
		t.Fatal("expected the fresh file to count as current before Invalidate")
	}
	u.Invalidate(EditionASN)
	if !u.Stale() {
		t.Error("expected an invalidated database to be stale")
	}

	changed, err := u.Update(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("expected the database to be replaced")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := EditionASN + " data"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Once repaired, the edition is checked conditionally again.
	if u.Stale() {
		t.Error("expected the repaired database to be current")
	}
	if _, err := u.Update(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(conditions) != 2 || conditions[0] != "" || conditions[1] == "" {
		t.Errorf("expected an unconditional and then a conditional request, got %q", conditions)
	}
}

// The database and the rename that puts it in place both reach the disk, so a
// crash does not leave a fresh looking but empty file.
func TestUpdateSyncsDatabase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(serveMaxmind(t)))
	defer srv.Close()

	var synced []string
	defer func(orig func(*os.File) error) { fsync = orig }(fsync)
	fsync = func(f *os.File) error {
		synced = append(synced, f.Name())
		return f.Sync()
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "GeoLite2-ASN.mmdb")
	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: path},
	}
	if _, err := u.Update(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(synced) != 2 {
		t.Fatalf("expected the file and the directory to be synced, got %q", synced)
	}
	if filepath.Dir(synced[0]) != dir || !strings.HasPrefix(filepath.Base(synced[0]), "GeoLite2-ASN.mmdb.") {
		t.Errorf("expected the temporary file to be synced first, got %q", synced[0])
	}
	if synced[1] != dir {
		t.Errorf("expected the directory to be synced after the rename, got %q", synced[1])
	}
}

// A download that died halfway leaves its temporary file behind. The next one
// clears those of its own database and nothing else.
func TestUpdateRemovesLeftoverTempFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(serveMaxmind(t)))
	defer srv.Close()

	dir := t.TempDir()
	keep := []string{
		"GeoLite2-ASN.mmdb",
		"GeoLite2-ASN.mmdb.bak",
		"GeoLite2-ASN.mmdb.12x",
		"GeoLite2-ASN.mmdb.",
		"GeoLite2-City.mmdb.123456",
		"other.123456",
	}
	leftovers := []string{"GeoLite2-ASN.mmdb.123456", "GeoLite2-ASN.mmdb.4294967295"}
	for _, name := range append(slices.Clone(keep), leftovers...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	u := &Updater{
		endpoint:   srv.URL,
		AccountID:  "12345",
		LicenseKey: "secret",
		Interval:   time.Hour,
		Databases:  map[string]string{EditionASN: filepath.Join(dir, "GeoLite2-ASN.mmdb")},
	}
	// The existing database is broken, so it is fetched rather than kept by a
	// 304.
	u.Invalidate(EditionASN)
	if _, err := u.Update(t.Context()); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(keep)
	if !slices.Equal(got, keep) {
		t.Errorf("got %q, want %q", got, keep)
	}
}

// The archive is bounded as a whole, also in the entries extract skips and
// in what follows the database.
func TestUpdateRejectsOversizedArchive(t *testing.T) {
	const limit = 64 << 10

	// Random bytes, so gzip cannot shrink them below the limit.
	noise := make([]byte, 2*limit)
	_, _ = rand.Read(noise)

	tests := []struct {
		name string
		data []byte
	}{
		{"skipped entry", archive(t, map[string]string{
			EditionASN + "_20240101/COPYRIGHT.txt":     string(noise),
			EditionASN + "_20240101/GeoLite2-ASN.mmdb": "database",
		})},
		{"trailing data", append(editionArchive(t, EditionASN), noise...)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if isChecksum(r) {
					writeChecksum(w, EditionASN, tt.data)
					return
				}
				_, _ = w.Write(tt.data)
			}))
			defer srv.Close()

			dir := t.TempDir()
			u := &Updater{
				endpoint:     srv.URL,
				AccountID:    "12345",
				LicenseKey:   "secret",
				Interval:     time.Hour,
				Databases:    map[string]string{EditionASN: filepath.Join(dir, "GeoLite2-ASN.mmdb")},
				archiveLimit: limit,
			}

			_, err := u.Update(t.Context())
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), "limit") {
				t.Errorf("expected the error to name the limit, got %q", err)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("expected nothing to be written, got %v", entries)
			}
		})
	}
}

// A date only counts for the database it was recorded for.
func TestReadLastModified(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.mmdb")
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if got := readLastModified(path); got != "" {
		t.Errorf("without a database: got %q", got)
	}
	write(path, "data")
	if got := readLastModified(path); got != "" {
		t.Errorf("without a date: got %q", got)
	}
	if err := writeLastModified(path, buildDate); err != nil {
		t.Fatal(err)
	}
	if got := readLastModified(path); got != buildDate {
		t.Errorf("got %q, want %q", got, buildDate)
	}
	write(path, "other data")
	if got := readLastModified(path); got != "" {
		t.Errorf("for another database: got %q", got)
	}
	write(lastModifiedPath(path), "10 yesterday")
	if got := readLastModified(path); got != "" {
		t.Errorf("for a broken date: got %q", got)
	}
	if err := writeLastModified(path, ""); err == nil {
		t.Error("expected an error for a missing date")
	}
}

// Without a usable date the database is still loaded, and fetched again on
// the next check.
func TestUpdateWithoutLastModified(t *testing.T) {
	var conditions []string
	serve := serveMaxmind(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isChecksum(r) {
			conditions = append(conditions, r.Header.Get("If-Modified-Since"))
		}
		serve(w, r)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	u := &Updater{endpoint: srv.URL, Interval: time.Hour, Databases: map[string]string{EditionASN: path}}
	for range 2 {
		if changed, err := u.Update(t.Context()); err != nil || !changed {
			t.Fatalf("got %t, %v, want a change", changed, err)
		}
	}
	if !slices.Equal(conditions, []string{"", ""}) {
		t.Errorf("expected unconditional requests, got %q", conditions)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Errorf("got mode %o, want 644", got)
	}
}

func TestUpdateStopsAfterTooManyRedirects(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Redirect(w, r, r.URL.String(), http.StatusFound)
	}))
	defer srv.Close()

	u := &Updater{endpoint: srv.URL, Databases: map[string]string{EditionASN: filepath.Join(t.TempDir(), "db.mmdb")}}
	_, err := u.Update(t.Context())
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Errorf("unexpected error: %v", err)
	}
	if got := requests.Load(); got != 10 {
		t.Errorf("got %d requests, want 10", got)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDownloadHasDefaultTimeout(t *testing.T) {
	var left time.Duration
	previous := client.Transport
	client.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		if deadline, ok := r.Context().Deadline(); ok {
			left = time.Until(deadline)
		}
		return nil, errors.New("offline")
	})
	t.Cleanup(func() { client.Transport = previous })

	u := &Updater{Databases: map[string]string{EditionASN: filepath.Join(t.TempDir(), "db.mmdb")}}
	if _, err := u.Update(t.Context()); err == nil {
		t.Fatal("expected an error")
	}
	if left <= 9*time.Minute || left > 10*time.Minute {
		t.Errorf("got %s until the deadline, want about 10 minutes", left)
	}
}

// A check that a shutdown cuts short is no failure to report.
func TestRefreshLogsNoErrorOnShutdown(t *testing.T) {
	var logged strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	u := &Updater{Databases: map[string]string{EditionASN: filepath.Join(t.TempDir(), "db.mmdb")}}
	if u.refresh(ctx, func() error { return nil }) {
		t.Error("expected the check to count as failed")
	}
	if logged.Len() != 0 {
		t.Errorf("expected no log line, got %q", logged.String())
	}
}

// The date of the previous database must not outlive it.
func TestUpdateDropsOldDate(t *testing.T) {
	srv := httptest.NewServer(serveMaxmind(t))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "GeoLite2-ASN.mmdb")
	if err := os.WriteFile(path, []byte(EditionASN+" old!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeLastModified(path, buildDate); err != nil {
		t.Fatal(err)
	}

	u := &Updater{endpoint: srv.URL, Interval: time.Hour, Databases: map[string]string{EditionASN: path}}
	if changed, err := u.Update(t.Context()); err != nil || !changed {
		t.Fatalf("got %t, %v, want a change", changed, err)
	}
	if got := readLastModified(path); got != "" {
		t.Errorf("got the old date %q", got)
	}
}
