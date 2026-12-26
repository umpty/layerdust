package plain_test

import (
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/umpty/layerdust/internal/plain"
)

func TestWritesOutWhatCannotBeSeen(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]string{
		"node:22":           "node:22",
		"with space":        "with space",
		"\u00e9\u6771":      "\u00e9\u6771",
		"a\nb":              `a\nb`,
		"\x1b[31mred":       `\x1b[31mred`,
		"left\u202eright":   `left\u202eright`,
		"zero\u200bwidth":   `zero\u200bwidth`,
		"no\u00a0break":     `no\u00a0break`,
		"stacked\u0301\xff": `stacked\u0301\ufffd`,
	} {
		if got := plain.Text(name); got != want {
			t.Errorf("Text(%q) = %s, want %s", name, got, want)
		}
	}
}

func TestWritesSizes(t *testing.T) {
	t.Parallel()

	for bytes, want := range map[int64]string{
		-1: "unknown", 0: "0 B", 999: "999 B", 1000: "1.0 kB", 99_900: "99.9 kB", 99_960: "100 kB", 999_499: "999 kB",
		999_500: "1.0 MB", 1_500_000: "1.5 MB", 123_456_789_012: "123 GB", 1<<63 - 1: "9.2 EB",
	} {
		if got := plain.Size(bytes); got != want {
			t.Errorf("Size(%d) = %s, want %s", bytes, got, want)
		}
	}
}

func TestWritesHowLongAgo(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)

	for passed, want := range map[string]string{
		"-1h": "just now", "119s": "just now", "2m": "2 minutes ago", "47h": "47 hours ago", "48h": "2 days ago",
		"1416h": "59 days ago", "1440h": "2 months ago", "19200h": "2 years ago",
	} {
		length, err := time.ParseDuration(passed)
		if err != nil {
			t.Fatalf("parse %s: %v", passed, err)
		}

		if got := plain.Ago(now.Add(-length), now); got != want {
			t.Errorf("%s: %s, want %s", passed, got, want)
		}
	}

	if got := plain.Ago(time.Time{}, now); got != "unknown" {
		t.Errorf("no time: %s", got)
	}
}

func TestShortensHashes(t *testing.T) {
	t.Parallel()

	hash := strings.Repeat("0123456789abcdef", 4)

	for name, want := range map[string]string{
		hash: "0123456789ab", "a@sha256:" + hash: "a@sha256:0123456789ab", "a" + hash: "a" + hash, "a\nb": `a\nb`,
	} {
		if got := plain.Name(name); got != want {
			t.Errorf("Name(%q) = %q", name, got)
		}
	}

	for id, want := range map[string]string{"sha256:0123456789abcdef": "0123456789ab", "short": "short", "": ""} {
		if got := plain.ShortID(id); got != want {
			t.Errorf("ShortID(%q) = %q", id, got)
		}
	}
}

func FuzzTextShowsOnlyWhatCanBeSeen(f *testing.F) {
	f.Add("node:22")
	f.Add("a\x1b[2J\u202e\xff\u0301")

	f.Fuzz(func(t *testing.T, name string) {
		text := plain.Text(name)
		for _, letter := range text {
			if !unicode.IsGraphic(letter) || unicode.IsSpace(letter) && letter != ' ' {
				t.Errorf("Text(%q) = %q", name, text)
			}
		}

		if again := plain.Text(text); again != text {
			t.Errorf("Text(%q) = %q", text, again)
		}
	})
}
