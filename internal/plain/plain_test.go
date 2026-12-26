package plain_test

import (
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/umpty/layerdust/internal/plain"
)

const (
	node  = "node:22"
	lines = "a\nb"
)

func TestWritesOutWhatCannotBeSeen(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]string{
		node:                node,
		"with space":        "with space",
		"\u00e9\u6771":      "\u00e9\u6771",
		lines:               `a\nb`,
		"\x1b[31mred":       `\x1b[31mred`,
		"left\u202eright":   `left\u202eright`,
		"zero\u200bwidth":   `zero\u200bwidth`,
		"filler\u3164":      `filler\u3164`,
		"half\uffa0":        `half\uffa0`,
		"choseong\u115f":    `choseong\u115f`,
		"braille\u2800":     `braille\u2800`,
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
		hash: "0123456789ab", "a@sha256:" + hash: "a@sha256:0123456789ab", "a" + hash: "a" + hash, lines: `a\nb`,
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

func TestQuotesForAShell(t *testing.T) {
	t.Parallel()

	for _, word := range []string{"", node, "it's odd", "a b", "$(id)", "a'b\x1bc\"d\\e", "-n", lines} {
		quoted := plain.Quote(word)
		if plain.Lines(quoted) != quoted {
			t.Errorf("Quote(%q) = %q, which is not safe to print", word, quoted)
		}

		output, err := exec.CommandContext(t.Context(), "bash", "-c", "printf %s "+strings.Replace(quoted, "-n", "'-n'", 1)).Output()
		if err != nil || string(output) != word {
			t.Errorf("Quote(%q) = %s gives %q, %v", word, quoted, output, err)
		}
	}
}

func TestCutsLongNames(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 50) + strings.Repeat("b", 50)

	if got, want := plain.Short(long), strings.Repeat("a", 40)+"..."+strings.Repeat("b", 17); got != want {
		t.Errorf("Short = %s", got)
	}

	if got := plain.Short(long[:60]); got != long[:60] {
		t.Errorf("Short = %s", got)
	}
}

func TestKeepsTheLinesOfAMessage(t *testing.T) {
	t.Parallel()

	if got := plain.Lines(" one\r\ntwo\x1b[2J\n"); got != "one\ntwo\\x1b[2J" {
		t.Errorf("Lines = %q", got)
	}
}

func FuzzTextShowsOnlyWhatCanBeSeen(f *testing.F) {
	f.Add(node)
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
