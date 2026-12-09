// Package i18n translates the TUI's user-facing text.
//
// Each language is one TOML file in locales/, embedded into the binary.
// English (en.toml) is the reference: every key the code uses must exist
// there, and any key another language leaves out falls back to it. Adding
// a language means adding one file; no Go code changes. See
// locales/README.md.
//
// Only the interactive UI is translated. pvpnctl output, daemon logs and
// errors coming back from the API stay in English: scripts parse the
// former, and the latter are what people paste into bug reports.
package i18n

import (
	"embed"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/BurntSushi/toml"
)

// Auto is the language preference that follows the system locale.
const Auto = "auto"

// Fallback is the language used when nothing else matches. It is also the
// reference catalog every other language is checked against.
const Fallback = "en"

//go:embed locales/*.toml
var localeFS embed.FS

// Language describes one available translation.
type Language struct {
	Code string // e.g. "de"
	Name string // the language's own name for itself, e.g. "Deutsch"
}

type catalog struct {
	Meta struct {
		Name string `toml:"name"`
	} `toml:"meta"`
	Strings   map[string]string `toml:"strings"`
	Countries map[string]string `toml:"countries"`
}

type state struct {
	pref string // what the user asked for: "auto" or a code
	code string // the language actually in use
	cat  *catalog
}

var (
	loadOnce sync.Once
	catalogs map[string]*catalog
	loadErr  error

	current atomic.Pointer[state]
)

func load() {
	loadOnce.Do(func() {
		catalogs = make(map[string]*catalog)
		entries, err := localeFS.ReadDir("locales")
		if err != nil {
			loadErr = err
			return
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".toml") {
				continue
			}
			data, err := localeFS.ReadFile(path.Join("locales", name))
			if err != nil {
				loadErr = err
				return
			}
			var c catalog
			if _, err := toml.Decode(string(data), &c); err != nil {
				loadErr = fmt.Errorf("locale %s: %w", name, err)
				return
			}
			catalogs[strings.TrimSuffix(name, ".toml")] = &c
		}
		if catalogs[Fallback] == nil {
			loadErr = fmt.Errorf("locale %s.toml missing", Fallback)
		}
	})
}

func active() *state {
	if s := current.Load(); s != nil {
		return s
	}
	load()
	s := &state{pref: Fallback, code: Fallback, cat: catalogs[Fallback]}
	current.CompareAndSwap(nil, s)
	return current.Load()
}

// Languages lists the available translations, English first, then by code.
func Languages() []Language {
	load()
	out := make([]Language, 0, len(catalogs))
	for code, c := range catalogs {
		name := c.Meta.Name
		if name == "" {
			name = code
		}
		out = append(out, Language{Code: code, Name: name})
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Code == Fallback) != (out[j].Code == Fallback) {
			return out[i].Code == Fallback
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// Supported reports whether code names an available translation.
func Supported(code string) bool {
	load()
	_, ok := catalogs[code]
	return ok
}

// SetLanguage switches the UI language. pref is "auto" (or empty) to follow
// the system locale, or a language code. An unknown code falls back to
// English rather than failing: a config file written by a newer version
// shouldn't stop an older one from starting.
func SetLanguage(pref string) {
	load()
	if pref == "" {
		pref = Auto
	}
	code := pref
	if pref == Auto {
		code = Detect()
	}
	if !Supported(code) {
		code = Fallback
	}
	current.Store(&state{pref: pref, code: code, cat: catalogs[code]})
}

// Preference returns the preference last passed to SetLanguage.
func Preference() string { return active().pref }

// Current returns the code of the language in use.
func Current() string { return active().code }

// Name returns the display name of a language code.
func Name(code string) string {
	load()
	if c, ok := catalogs[code]; ok && c.Meta.Name != "" {
		return c.Meta.Name
	}
	return code
}

// Detect picks a supported language from the environment, the way gettext
// does: LANGUAGE (a colon-separated priority list) wins unless the locale
// is C/POSIX, then LC_ALL, LC_MESSAGES and LANG. Falls back to English.
func Detect() string {
	return detect(os.Getenv)
}

func detect(getenv func(string) string) string {
	load()
	locale := ""
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := getenv(k); v != "" {
			locale = v
			break
		}
	}
	if locale == "C" || locale == "POSIX" || strings.HasPrefix(locale, "C.") {
		return Fallback
	}
	var candidates []string
	if list := getenv("LANGUAGE"); list != "" {
		candidates = append(candidates, strings.Split(list, ":")...)
	}
	candidates = append(candidates, locale)
	for _, c := range candidates {
		if code := normalize(c); code != "" && Supported(code) {
			return code
		}
	}
	return Fallback
}

// normalize turns "de_DE.UTF-8@euro" or "de-AT" into "de".
func normalize(locale string) string {
	locale = strings.TrimSpace(locale)
	for _, sep := range []string{".", "@", "_", "-"} {
		if i := strings.Index(locale, sep); i >= 0 {
			locale = locale[:i]
		}
	}
	return strings.ToLower(locale)
}

// T returns the translation of key in the current language, falling back
// to English and then to the key itself. With args, the translation is a
// fmt format string.
func T(key string, args ...any) string {
	s := lookup(key)
	if len(args) > 0 {
		return fmt.Sprintf(s, args...)
	}
	return s
}

// Plural picks key+".one" when n is 1 and key+".other" otherwise, and
// formats it with n followed by args.
func Plural(key string, n int, args ...any) string {
	form := ".other"
	if n == 1 {
		form = ".one"
	}
	return fmt.Sprintf(lookup(key+form), append([]any{n}, args...)...)
}

// Country returns the name of a country in the current language, or the
// code itself when no translation knows it.
func Country(code string) string {
	code = strings.ToUpper(code)
	for _, c := range lookupChain() {
		if s, ok := c.Countries[code]; ok {
			return s
		}
	}
	return code
}

// CountryEnglish returns the English name of a country, so search can
// match it whatever language the UI is in.
func CountryEnglish(code string) string {
	load()
	if c := catalogs[Fallback]; c != nil {
		if s, ok := c.Countries[strings.ToUpper(code)]; ok {
			return s
		}
	}
	return code
}

func lookup(key string) string {
	for _, c := range lookupChain() {
		if s, ok := c.Strings[key]; ok {
			return s
		}
	}
	return key
}

// lookupChain is the current catalog, then English. Either can be nil if
// a locale failed to parse; lookups then fall through to the key.
func lookupChain() []*catalog {
	chain := make([]*catalog, 0, 2)
	if c := active().cat; c != nil {
		chain = append(chain, c)
	}
	if c := catalogs[Fallback]; c != nil {
		chain = append(chain, c)
	}
	return chain
}

// LoadError reports a problem parsing the embedded locale files. It is
// checked by tests; at runtime a broken locale just means English.
func LoadError() error {
	load()
	return loadErr
}
