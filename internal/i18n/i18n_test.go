package i18n

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMain(m *testing.M) {
	load()
	os.Exit(m.Run())
}

func TestLocalesParse(t *testing.T) {
	if err := LoadError(); err != nil {
		t.Fatal(err)
	}
	if !Supported("en") || !Supported("de") {
		t.Fatalf("en and de must be bundled, have %v", Languages())
	}
	if got := Languages()[0].Code; got != Fallback {
		t.Errorf("English should be listed first, got %q", got)
	}
}

// keyRe matches the string literals in the TUI that are i18n keys.
var keyRe = regexp.MustCompile(`"((?:nav|app|login|status|servers|settings)\.[a-z0-9_.]+)"`)

// usedKeys collects every catalog key the TUI source refers to.
func usedKeys(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("../tui/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no TUI sources found: %v", err)
	}
	used := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range keyRe.FindAllStringSubmatch(string(data), -1) {
			used[m[1]] = true
		}
	}
	return used
}

// Every key the code uses must be in English, or it renders as the raw key.
// Plural keys are used by base name and stored as .one and .other.
func TestUsedKeysExist(t *testing.T) {
	en := catalogs[Fallback].Strings
	for key := range usedKeys(t) {
		_, plain := en[key]
		_, one := en[key+".one"]
		_, other := en[key+".other"]
		if !plain && (!one || !other) {
			t.Errorf("key %q is used in internal/tui but missing from en.toml", key)
		}
	}
}

// The reverse: an English key nothing uses is dead weight for translators.
func TestNoUnusedKeys(t *testing.T) {
	used := usedKeys(t)
	for key := range catalogs[Fallback].Strings {
		base := strings.TrimSuffix(strings.TrimSuffix(key, ".one"), ".other")
		if !used[key] && !used[base] {
			t.Errorf("en.toml key %q is not used anywhere in internal/tui", key)
		}
	}
}

// Translations may only use keys English has; anything else is a typo.
func TestNoUnknownKeys(t *testing.T) {
	en := catalogs[Fallback]
	for code, c := range catalogs {
		for key := range c.Strings {
			if _, ok := en.Strings[key]; !ok {
				t.Errorf("%s.toml: key %q does not exist in en.toml", code, key)
			}
		}
		for cc := range c.Countries {
			if _, ok := en.Countries[cc]; !ok {
				t.Errorf("%s.toml: country %q does not exist in en.toml", code, cc)
			}
		}
	}
}

// German ships complete; other languages may be partial.
func TestGermanComplete(t *testing.T) {
	en, de := catalogs[Fallback], catalogs["de"]
	for key := range en.Strings {
		if _, ok := de.Strings[key]; !ok {
			t.Errorf("de.toml is missing %q", key)
		}
	}
	for cc := range en.Countries {
		if _, ok := de.Countries[cc]; !ok {
			t.Errorf("de.toml is missing country %q", cc)
		}
	}
}

var verbRe = regexp.MustCompile(`%(?:\[(\d+)\])?[-+# 0]*\d*(?:\.\d+)?([a-zA-Z%])`)

// verbs maps argument position to verb, so "%[2]s %[1]d" and "%d %s" can
// be compared however a translation reorders them.
func verbs(s string) map[int]byte {
	out := map[int]byte{}
	next := 1
	for _, m := range verbRe.FindAllStringSubmatch(s, -1) {
		if m[2] == "%" {
			continue
		}
		pos := next
		if m[1] != "" {
			pos, _ = strconv.Atoi(m[1])
		}
		out[pos] = m[2][0]
		next = pos + 1
	}
	return out
}

func TestPlaceholdersMatch(t *testing.T) {
	en := catalogs[Fallback].Strings
	for code, c := range catalogs {
		for key, s := range c.Strings {
			want, got := verbs(en[key]), verbs(s)
			if len(want) != len(got) {
				t.Errorf("%s.toml %q: placeholders %v, English has %v", code, key, got, want)
				continue
			}
			for pos, v := range want {
				if got[pos] != v {
					t.Errorf("%s.toml %q: argument %d is %%%c, English has %%%c", code, key, pos, got[pos], v)
				}
			}
		}
	}
}

// fitLimits is how many columns a string has before it wraps or spills:
// the inner width of the box it is drawn in (box width less padding), or
// the sidebar's connect button. Keep in step with the widths in
// internal/tui (StyleBox padding is 2 per side).
var fitLimits = map[string]int{
	"login.help":               46, // login box, 50
	"status.help_connected":    46, // status box, 50
	"status.help_reconnecting": 46,
	"status.help_disconnected": 46,
	"status.help_error":        56, // error box, 60
	"settings.help":            66, // settings box, 70
	"settings.help_language":   46, // language picker, 50
	"servers.btn_connecting":   16, // connect button
	"servers.btn_change":       16,
	"servers.btn_connect":      16,
}

// A key-hint line that wraps splits a "[key] action" pair across two
// lines, which is hard to read. Applies to every language.
func TestStringsFit(t *testing.T) {
	for code, c := range catalogs {
		for key, limit := range fitLimits {
			s, ok := c.Strings[key]
			if !ok {
				continue
			}
			if n := utf8.RuneCountInString(s); n > limit {
				t.Errorf("%s.toml %q is %d columns, the box holds %d: %q", code, key, n, limit, s)
			}
		}
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"LANG": "de_DE.UTF-8"}, "de"},
		{map[string]string{"LANG": "de_AT.UTF-8@euro"}, "de"},
		{map[string]string{"LANG": "en_US.UTF-8"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "LC_MESSAGES": "de_DE.UTF-8"}, "de"},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_ALL": "en_GB.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "LANGUAGE": "ja:de:en"}, "de"},
		{map[string]string{"LANG": "C", "LANGUAGE": "de"}, "en"},
		{map[string]string{"LANG": "C.UTF-8"}, "en"},
		{map[string]string{}, "en"},
	}
	for _, c := range cases {
		got := detect(func(k string) string { return c.env[k] })
		if got != c.want {
			t.Errorf("detect(%v) = %q, want %q", c.env, got, c.want)
		}
	}
}

func TestSetLanguageAndFallback(t *testing.T) {
	t.Cleanup(func() { SetLanguage(Fallback) })

	SetLanguage("de")
	if Current() != "de" || T("nav.settings") != "Einstellungen" {
		t.Fatalf("German not applied: %s / %q", Current(), T("nav.settings"))
	}
	if got := Plural("servers.count", 1); got != "1 Server" {
		t.Errorf("Plural one: %q", got)
	}
	if got := Country("de"); got != "Deutschland" {
		t.Errorf("Country: %q", got)
	}
	if got := CountryEnglish("de"); got != "Germany" {
		t.Errorf("CountryEnglish: %q", got)
	}

	SetLanguage("xx")
	if Current() != Fallback || Preference() != "xx" {
		t.Errorf("unknown language should fall back to English, got %s (pref %s)", Current(), Preference())
	}
	if got := T("does.not.exist"); got != "does.not.exist" {
		t.Errorf("missing key should render as itself, got %q", got)
	}
	if got := Plural("servers.list_title", 3, "🇩🇪", "DE"); got != "🇩🇪 DE — 3 servers" {
		t.Errorf("reordered plural args: %q", got)
	}
}

func TestLanguagesSorted(t *testing.T) {
	langs := Languages()
	codes := make([]string, 0, len(langs))
	for _, l := range langs[1:] {
		codes = append(codes, l.Code)
	}
	if !sort.StringsAreSorted(codes) {
		t.Errorf("languages after English should be sorted: %v", codes)
	}
}
