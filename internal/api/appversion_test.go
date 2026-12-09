package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// withAppVersionState gives a test a fresh version state, a temp cache file
// and a local versions.yml server that reports upstreamVersion.
func withAppVersionState(t *testing.T, upstreamVersion string) (cachePath string, lookups *int64) {
	t.Helper()
	lookups = new(int64)
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(lookups, 1)
		w.Write([]byte("version: " + upstreamVersion + "\ntime: 2026/11/27 08:03\n---\nversion: 1.0.0\n"))
	}))
	t.Cleanup(src.Close)

	cachePath = filepath.Join(t.TempDir(), "appversion")
	oldState, oldURLs, oldCache := appVer, versionSourceURLs, appVersionCacheFile
	t.Cleanup(func() { appVer, versionSourceURLs, appVersionCacheFile = oldState, oldURLs, oldCache })

	appVer = &appVersionState{core: BuiltinCoreVersion}
	versionSourceURLs = []string{src.URL}
	appVersionCacheFile = func() string { return cachePath }
	return cachePath, lookups
}

// floorServer mimics Proton's API: it answers 5003 to any appversion other
// than want, and 200 to want.
func floorServer(t *testing.T, want string, hits *int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(hits, 1)
		if r.Header.Get("x-pm-appversion") != want {
			w.WriteHeader(422)
			w.Write([]byte(`{"Code":5003,"Error":"This version of the app is no longer supported"}`))
			return
		}
		w.Write([]byte(`{"Code":1000,"IP":"1.2.3.4"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAppVersion_HealsOn5003AndPersists(t *testing.T) {
	cachePath, lookups := withAppVersionState(t, "99.1.0")
	var hits int64
	srv := floorServer(t, "linux-vpn@99.1.0", &hits)

	c := NewClient(nil)
	c.SetBaseURL(srv.URL)
	loc, err := c.GetLocation(context.Background())
	if err != nil {
		t.Fatalf("expected the client to heal past 5003, got %v", err)
	}
	if loc.IP != "1.2.3.4" {
		t.Fatalf("unexpected response %+v", loc)
	}
	if got := atomic.LoadInt64(&hits); got != 2 {
		t.Errorf("want 1 rejected + 1 healed request, got %d", got)
	}
	if got := atomic.LoadInt64(lookups); got != 1 {
		t.Errorf("want 1 upstream lookup, got %d", got)
	}
	if got := UserAgent(); !strings.Contains(got, "99.1.0") {
		t.Errorf("User-Agent did not follow the new version: %q", got)
	}
	data, _ := os.ReadFile(cachePath)
	if strings.TrimSpace(string(data)) != "99.1.0" {
		t.Errorf("version not persisted, cache holds %q", data)
	}

	// A fresh process must pick up the persisted version without
	// taking another 5003 first.
	appVer = &appVersionState{core: BuiltinCoreVersion}
	if got := AppVersion(); got != "linux-vpn@99.1.0" {
		t.Errorf("restart did not load cached version: %q", got)
	}
}

func TestAppVersion_NoRetryWhenUpstreamNotNewer(t *testing.T) {
	_, _ = withAppVersionState(t, BuiltinCoreVersion)
	var hits int64
	srv := floorServer(t, "linux-vpn@99.9.9", &hits)

	c := NewClient(nil)
	c.SetBaseURL(srv.URL)
	_, err := c.GetLocation(context.Background())
	if err == nil {
		t.Fatal("expected 5003")
	}
	if !strings.Contains(err.Error(), "PVPN_APPVERSION") {
		t.Errorf("5003 error should point at the override: %v", err)
	}
	if got := atomic.LoadInt64(&hits); got != 1 {
		t.Errorf("must not resend with the same version, got %d requests", got)
	}
}

func TestAppVersion_PinnedNeverDiscovers(t *testing.T) {
	_, lookups := withAppVersionState(t, "99.1.0")
	appVer.header, appVer.pinned = "linux-vpn@1.0.0", true
	var hits int64
	srv := floorServer(t, "linux-vpn@99.1.0", &hits)

	c := NewClient(nil)
	c.SetBaseURL(srv.URL)
	if _, err := c.GetLocation(context.Background()); err == nil {
		t.Fatal("pinned version should stay rejected")
	}
	if got := atomic.LoadInt64(lookups); got != 0 {
		t.Errorf("pinned version must not look upstream, did %d times", got)
	}
}

func TestAppVersion_ConcurrentCallersLookUpOnce(t *testing.T) {
	_, lookups := withAppVersionState(t, "99.1.0")
	var hits int64
	srv := floorServer(t, "linux-vpn@99.1.0", &hits)

	c := NewClient(nil)
	c.SetBaseURL(srv.URL)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.GetLocation(context.Background())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("caller failed: %v", err)
		}
	}
	if got := atomic.LoadInt64(lookups); got != 1 {
		t.Errorf("want a single upstream lookup, got %d", got)
	}
}

func TestAppVersion_StaleCacheIgnored(t *testing.T) {
	cachePath, _ := withAppVersionState(t, BuiltinCoreVersion)
	os.WriteFile(cachePath, []byte("1.0.0\n"), 0644)
	if got := AppVersion(); got != "linux-vpn@"+BuiltinCoreVersion {
		t.Errorf("older cached version must not downgrade the built-in one: %q", got)
	}
}

func TestParseVersionsYML(t *testing.T) {
	for in, want := range map[string]string{
		"version: 6.3.0\ntime: x\n":  "6.3.0",
		"# c\nversion: \"6.10.2\"\n": "6.10.2",
		"version: 6.3.0-beta\n":      "",
		"time: x\n":                  "",
	} {
		got, err := parseVersionsYML(strings.NewReader(in))
		if want == "" {
			if err == nil {
				t.Errorf("%q: expected error, got %q", in, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"6.3.0", "6.2.0", 1},
		{"6.10.0", "6.9.9", 1},
		{"5.2.5", "6.0.0", -1},
		{"6.3.0", "6.3.0", 0},
		{"garbage", "1.0.0", -1},
	}
	for _, c := range cases {
		if got := compareSemver(c.a, c.b); got != c.want {
			t.Errorf("compareSemver(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
