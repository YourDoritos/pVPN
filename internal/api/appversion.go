package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/YourDoritos/pvpn/internal/config"
)

// Proton's API rejects any x-pm-appversion below a per-app floor with error
// 5003 ("This version of the app is no longer supported"), and raises that
// floor every few weeks. The official Linux client builds the header from
// the version of python-proton-vpn-api-core, NOT the GTK app (see
// SessionHolder._get_app_version_header_value / ClientTypeMetadata in that
// repo). So that package's release stream is what we have to follow.
//
// A hard-coded version breaks every user the moment the floor moves past
// it. We fix that at runtime: on 5003 the client asks upstream for the
// current api-core version, switches to it, persists it to disk, and
// retries once. BuiltinCoreVersion is only the starting point.

// BuiltinCoreVersion is the python-proton-vpn-api-core version compiled in.
// It's kept current by .github/workflows/appversion-canary.yml, but even a
// stale value heals itself at runtime.
const BuiltinCoreVersion = "6.3.0"

const (
	appVersionPrefix = "linux-vpn@"

	// CodeAppVersionUnsupported is Proton's "update your app" API code.
	CodeAppVersionUnsupported = 5003

	// minDiscoveryInterval bounds how often a run of 5003s can trigger an
	// upstream lookup. Without it, every queued request would hit GitHub.
	minDiscoveryInterval = 5 * time.Minute

	discoveryTimeout = 10 * time.Second
)

// versionSourceURLs list where the current api-core version is published,
// in the order we try them. raw.githubusercontent.com isn't counted against
// the GitHub REST API's anonymous rate limit. Package vars so tests can
// point them at a local server.
var versionSourceURLs = []string{
	"https://raw.githubusercontent.com/ProtonVPN/python-proton-vpn-api-core/stable/versions.yml",
	"https://raw.githubusercontent.com/ProtonVPN/python-proton-vpn-api-core/master/versions.yml",
}

// appVersionCacheFile is where a discovered version is persisted so that
// restarts don't hit 5003 again first. It's a var so tests can redirect it.
var appVersionCacheFile = func() string {
	return filepath.Join(config.DataDir(), "appversion")
}

var semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

type appVersionState struct {
	mu      sync.RWMutex
	core    string // bare semver, e.g. "6.3.0"
	pinned  bool   // PVPN_APPVERSION set: never auto-update
	header  string // explicit x-pm-appversion override
	ua      string // explicit User-Agent override
	loaded  bool   // cache file consulted
	lastTry time.Time

	discoverMu sync.Mutex // single-flights discovery
}

var appVer = newAppVersionState()

func newAppVersionState() *appVersionState {
	s := &appVersionState{core: BuiltinCoreVersion}
	if v := os.Getenv("PVPN_APPVERSION"); v != "" {
		s.header = v
		s.pinned = true
	}
	s.ua = os.Getenv("PVPN_USERAGENT")
	return s
}

// ensureLoaded adopts the persisted version if it's newer than the
// compiled-in one. Done lazily, not in an init func, so it reads the data
// dir only after the binary has decided where that is.
func (s *appVersionState) ensureLoaded() {
	s.mu.RLock()
	loaded := s.loaded
	s.mu.RUnlock()
	if loaded {
		return
	}
	cached := readCachedCoreVersion()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		return
	}
	s.loaded = true
	if cached != "" && compareSemver(cached, s.core) > 0 {
		s.core = cached
	}
}

// AppVersion returns the x-pm-appversion header value currently in use.
func AppVersion() string {
	appVer.ensureLoaded()
	appVer.mu.RLock()
	defer appVer.mu.RUnlock()
	if appVer.header != "" {
		return appVer.header
	}
	return appVersionPrefix + appVer.core
}

// UserAgent returns the User-Agent header value currently in use. It
// tracks the same version as AppVersion unless PVPN_USERAGENT is set.
func UserAgent() string {
	appVer.ensureLoaded()
	appVer.mu.RLock()
	defer appVer.mu.RUnlock()
	if appVer.ua != "" {
		return appVer.ua
	}
	return "ProtonVPN/" + appVer.core + " (Linux; go-pvpn)"
}

// PinAppVersion pins explicit header values and disables automatic
// healing, exactly like PVPN_APPVERSION does. It exists for embedders
// that cannot use environment variables (the Android gomobile bridge
// in the sibling ../pVPN-android repo) and must guarantee a specific identity:
// probing showed the API answers android-vpn@* identifies with 401
// regardless of User-Agent, while the linux-vpn@ pair returns SRP
// params. Either value may be empty to pin only the other.
func PinAppVersion(header, userAgent string) {
	appVer.mu.Lock()
	defer appVer.mu.Unlock()
	if header != "" {
		appVer.header = header
		appVer.pinned = true
	}
	if userAgent != "" {
		appVer.ua = userAgent
	}
}

// healAppVersion is called after a request sent with usedHeader came back
// with 5003. It reports whether the caller should retry, which happens when
// a newer version is now in place (discovered here, or already switched to
// by a concurrent caller).
func healAppVersion(ctx context.Context, usedHeader string) bool {
	if appVer.pinned {
		return false
	}

	appVer.discoverMu.Lock()
	defer appVer.discoverMu.Unlock()

	// Someone else moved us forward while this request was in flight.
	if AppVersion() != usedHeader {
		return true
	}

	appVer.mu.Lock()
	if !appVer.lastTry.IsZero() && time.Since(appVer.lastTry) < minDiscoveryInterval {
		appVer.mu.Unlock()
		return false
	}
	appVer.lastTry = time.Now()
	current := appVer.core
	appVer.mu.Unlock()

	latest, err := discoverCoreVersion(ctx)
	if err != nil || compareSemver(latest, current) <= 0 {
		return false
	}

	appVer.mu.Lock()
	appVer.core = latest
	appVer.mu.Unlock()
	writeCachedCoreVersion(latest)
	return true
}

// discoverCoreVersion fetches the newest python-proton-vpn-api-core version
// from the first source that returns a valid one.
func discoverCoreVersion(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	client := &http.Client{Timeout: discoveryTimeout}
	var lastErr error
	for _, u := range versionSourceURLs {
		v, err := fetchVersionsYML(ctx, client, u)
		if err == nil {
			return v, nil
		}
		lastErr = err
	}
	return "", fmt.Errorf("discover app version: %w", lastErr)
}

func fetchVersionsYML(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "go-pvpn")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return parseVersionsYML(io.LimitReader(resp.Body, 64<<10))
}

// parseVersionsYML returns the first `version:` entry of a Proton
// versions.yml changelog, which is the newest release.
func parseVersionsYML(r io.Reader) (string, error) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "version:") {
			continue
		}
		v := strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "version:")), `"'`)
		if !semverRe.MatchString(v) {
			return "", fmt.Errorf("unexpected version %q", v)
		}
		return v, nil
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no version entry found")
}

func readCachedCoreVersion() string {
	data, err := os.ReadFile(appVersionCacheFile())
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(data))
	if !semverRe.MatchString(v) {
		return ""
	}
	return v
}

// writeCachedCoreVersion is best-effort: the TUI's standalone mode runs
// unprivileged and may not be able to write the data dir, and that's fine.
func writeCachedCoreVersion(v string) {
	path := appVersionCacheFile()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(v+"\n"), 0644); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
	}
}

// compareSemver compares two X.Y.Z strings. Invalid input sorts lowest.
func compareSemver(a, b string) int {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	switch {
	case !okA && !okB:
		return 0
	case !okA:
		return -1
	case !okB:
		return 1
	}
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parseSemver(s string) ([3]int, bool) {
	var out [3]int
	if !semverRe.MatchString(s) {
		return out, false
	}
	for i, p := range strings.SplitN(s, ".", 3) {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
