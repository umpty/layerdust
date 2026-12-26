// Package plain writes names, sizes and times for a terminal.
package plain

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	thousand = 1000
	day      = 24 * time.Hour
	month    = 30 * day
	year     = 365 * day
	shown    = 2
	longID   = 12
)

// Count writes a number with its noun.
func Count(number int, noun string) string {
	if number == 1 {
		return "1 " + noun
	}

	return strconv.Itoa(number) + " " + noun + "s"
}

// Text makes a name from the daemon safe to print: what cannot be seen is written out, so that it cannot deceive.
func Text(name string) string {
	safe := true

	for _, letter := range name {
		if !visible(letter) {
			safe = false

			break
		}
	}

	if safe {
		return name
	}

	var text strings.Builder

	for _, letter := range name {
		if visible(letter) {
			text.WriteRune(letter)

			continue
		}

		quoted := strconv.QuoteToASCII(string(letter))
		text.WriteString(quoted[1 : len(quoted)-1])
	}

	return text.String()
}

func visible(letter rune) bool {
	return letter == ' ' || letter != unicode.ReplacementChar && unicode.IsGraphic(letter) && !unicode.IsSpace(letter) &&
		!unicode.Is(unicode.Mn, letter) && !unicode.Is(unicode.Me, letter)
}

// Size writes a number of bytes in the decimal units that docker uses.
func Size(bytes int64) string {
	if bytes < 0 {
		return "unknown"
	}

	if bytes < thousand {
		return strconv.FormatInt(bytes, 10) + " B"
	}

	value := float64(bytes)
	unit := ""

	for _, unit = range []string{"kB", "MB", "GB", "TB", "PB", "EB"} {
		value /= thousand
		if math.Round(value*float64(precision(value))) < thousand*float64(precision(value)) {
			break
		}
	}

	if precision(value) == 1 {
		return fmt.Sprintf("%.0f %s", value, unit)
	}

	return fmt.Sprintf("%.1f %s", value, unit)
}

func precision(value float64) int {
	const oneDecimal, below = 10, 100

	if value < below-0.05 {
		return oneDecimal
	}

	return 1
}

// Ago writes how long ago a moment was, in the largest unit that fits at least twice.
func Ago(moment, now time.Time) string {
	if moment.IsZero() || moment.Unix() <= 0 {
		return "unknown"
	}

	passed := now.Sub(moment)
	if passed < shown*time.Minute {
		return "just now"
	}

	for _, unit := range []struct {
		length time.Duration
		name   string
	}{{year, "years"}, {month, "months"}, {day, "days"}, {time.Hour, "hours"}, {time.Minute, "minutes"}} {
		if passed >= shown*unit.length {
			return fmt.Sprintf("%d %s ago", passed/unit.length, unit.name)
		}
	}

	return "just now"
}

// Name makes a name safe to print and cuts the hash in it to the length that docker prints.
func Name(name string) string {
	const whole = 64

	place := len(name) - whole
	if place >= 0 && (place == 0 || strings.HasSuffix(name[:place], "@sha256:")) &&
		strings.Trim(name[place:], "0123456789abcdef") == "" {
		name = name[:place+longID]
	}

	return Text(name)
}

// ShortID cuts the hash of an object to the length that docker prints.
func ShortID(id string) string {
	id = id[strings.IndexByte(id, ':')+1:]
	if len(id) > longID {
		return id[:longID]
	}

	return id
}
