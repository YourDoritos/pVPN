# Translations

Each language is one TOML file in this folder, named after its
[ISO 639-1](https://en.wikipedia.org/wiki/List_of_ISO_639-1_codes) code
(`de.toml`, `fr.toml`, `tr.toml`, ...). The files are compiled into the
binary, so adding a language needs no Go changes.

## Adding a language

1. Copy `en.toml` to `<code>.toml`.
2. Set `[meta] name` to the language's own name for itself (`Français`,
   `Türkçe`). That's what the Settings tab shows.
3. Translate the values. Leave the keys as they are.
4. Run `go test ./internal/i18n/` and open a pull request.

Anything you leave out falls back to English, so a partial translation
still works.

## Things to watch

- **Placeholders.** Keep `%d`, `%s`, `%v` and `%[1]d` in your text. You may
  move them around, and the numbered form (`%[2]s`) lets you reorder them.
  The tests check that every translation uses the same placeholders as
  English.
- **Plurals.** Keys ending in `.one` are used when the count is exactly 1,
  `.other` otherwise.
- **Width.** The server sidebar is 22 columns wide and the connect button
  holds 16 characters. Keep the `servers.btn_*` and `servers.nav_*` strings
  short. Key-hint lines (`*.help*`) must fit their box on one line; the
  tests list each limit (`fitLimits` in `i18n_test.go`) and fail on a line
  that would wrap.
- **Key hints** are written `[key] action — [key] action`.
- **Key names** in brackets are keys on the keyboard. Use the names printed
  on keyboards in your language (German writes `[Strg+C]`, French `[Échap]`).
- **Countries** under `[countries]` are keyed by ISO 3166-1 alpha-2 code,
  plus `XK` for Kosovo, which Proton uses. English lists every code.

## How the language is chosen

With `language = "auto"` (the default) pVPN follows the system locale:
`LANGUAGE`, then `LC_ALL`, `LC_MESSAGES` and `LANG`, the same order gettext
uses. A language picked in Settings is saved as `[ui] language` in
`/etc/pvpn/config.toml`.
