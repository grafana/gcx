package output

import (
	"os"
	"strings"
	"sync/atomic"
)

// Status symbols prefix the lines written by Success, Warning, Error and Info.
// They are Unicode by default and fall back to ASCII when the locale says the
// terminal is not UTF-8, so a terminal or font without the glyphs does not
// print question marks.
const (
	unicodeSuccess = "✔"
	unicodeWarning = "⚠"
	unicodeError   = "✘"
	unicodeInfo    = "ℹ"

	asciiSuccess = "[ok]"
	asciiWarning = "[!]"
	asciiError   = "[x]"
	asciiInfo    = "[i]"
)

// SuccessSymbol returns the symbol that marks a successful step.
func SuccessSymbol() string { return pick(unicodeSuccess, asciiSuccess) }

// WarningSymbol returns the symbol that marks a warning.
func WarningSymbol() string { return pick(unicodeWarning, asciiWarning) }

// ErrorSymbol returns the symbol that marks an error.
func ErrorSymbol() string { return pick(unicodeError, asciiError) }

// InfoSymbol returns the symbol that marks an informational line.
func InfoSymbol() string { return pick(unicodeInfo, asciiInfo) }

// asciiOverride forces the ASCII symbols. The default is Unicode, so tests and
// library callers do not depend on the locale. The root command decides once per
// invocation from the locale (see DetectASCIISymbols).
//
//nolint:gochecknoglobals
var asciiOverride atomic.Bool

// SetASCIISymbols selects the ASCII status symbols (true) or the Unicode ones
// (false). The root command's PersistentPreRun calls it once per invocation.
func SetASCIISymbols(ascii bool) {
	asciiOverride.Store(ascii)
}

// DetectASCIISymbols reports whether the locale asks for ASCII status symbols,
// that is, whether its charset is not UTF-8.
func DetectASCIISymbols() bool {
	return !localeIsUTF8()
}

func pick(unicode, ascii string) string {
	if asciiOverride.Load() {
		return ascii
	}
	return unicode
}

// localeIsUTF8 reports whether the locale charset is UTF-8. The first non-empty
// of LC_ALL, LC_CTYPE and LANG decides, as in POSIX. With none set, it assumes
// UTF-8: that is the default on current systems, and it keeps the existing
// output unchanged unless the environment explicitly asks for something else.
func localeIsUTF8() bool {
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if value := os.Getenv(name); value != "" {
			value = strings.ToLower(value)
			return strings.Contains(value, "utf-8") || strings.Contains(value, "utf8")
		}
	}
	return true
}
