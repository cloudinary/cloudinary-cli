package suggest

import (
	"slices"
	"testing"
)

func TestClosest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		input      string
		candidates []string
		want       []string
	}{
		{"one extra letter", "errrors", []string{"errors", "version"}, []string{"errors"}},
		{"one missing letter", "cod", []string{"code", "exit_code", "meaning", "fix"}, []string{"code"}},
		{"nothing within two", "upload", []string{"errors", "version", "config"}, nil},
		{"more than three in range, nearest first", "abcd",
			[]string{"abxy", "abcx", "abcd", "axcd", "abc"},
			[]string{"abcd", "abcx", "axcd"}},
		{"ties keep candidate order", "cat", []string{"hat", "cot", "bat"}, []string{"hat", "cot", "bat"}},
		{"case-insensitive, candidate returned as given", "CODE", []string{"code", "Fix"}, []string{"code"}},
		{"mixed-case candidate returned as given", "upload", []string{"Upload"}, []string{"Upload"}},
		{"multi-byte rune is one edit", "日本人", []string{"日本語", "abc"}, []string{"日本語"}},
		{"accented letter is one edit", "cafe", []string{"café"}, []string{"café"}},
		{"exact match comes first", "fix", []string{"fox", "fix", "six"}, []string{"fix", "fox", "six"}},
		{"empty name", "", []string{"a", "ab", "abc"}, nil},
		{"nil candidates", "code", nil, nil},
		{"empty candidates ignored", "abc", []string{"", "abcd"}, []string{"abcd"}},
		{"duplicates collapsed", "cod", []string{"code", "code", "code"}, []string{"code"}},
		{"length cut-off", "abc", []string{"abcde"}, nil},

		// The distance allowed is a third of the name's length in runes, at most 2.
		{"4 runes, 2 edits is too far", "nope", []string{"code", "exit_code", "meaning", "fix"}, nil},
		{"4 runes, 1 edit matches", "nope", []string{"note"}, []string{"note"}},
		{"5 runes, 2 edits is too far", "abcde", []string{"abxye", "abc"}, nil},
		{"5 runes, 1 edit matches", "abcde", []string{"abxye", "abcd"}, []string{"abcd"}},
		{"6 runes, 2 edits matches", "abcdef", []string{"abxyef"}, []string{"abxyef"}},
		{"6 runes, 3 edits is too far", "abcdef", []string{"axyzef"}, nil},
		{"7 runes, distance capped at 2", "abcdefg", []string{"axyzefg", "abxyefg"}, []string{"abxyefg"}},
		{"2 runes, one edit is too far", "ab", []string{"abc", "a", "xb"}, nil},
		{"2 runes, case-insensitive equal matches", "ab", []string{"abc", "AB"}, []string{"AB"}},
		{"1 rune, only the same letter", "x", []string{"y", "X"}, []string{"X"}},
		{"multi-byte runes count as one each", "日本", []string{"日本語"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Closest(tt.input, tt.candidates)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Closest(%q, %q) = %q, want %q", tt.input, tt.candidates, got, tt.want)
			}
			if tt.want == nil && got != nil {
				t.Fatalf("Closest(%q, %q) = non-nil empty slice, want nil", tt.input, tt.candidates)
			}
		})
	}
}

func TestLevenshtein(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want int
	}{
		{"kitten", "sitting", 3},
		{"", "abc", 3},
		{"abc", "", 3},
		{"", "", 0},
		{"same", "same", 0},
		{"flaw", "lawn", 2},
		{"日本人", "日本語", 1},
		{"naïve", "naive", 1},
	}
	for _, tt := range tests {
		t.Run(tt.a+"/"+tt.b, func(t *testing.T) {
			t.Parallel()
			if got := levenshtein(tt.a, tt.b); got != tt.want {
				t.Fatalf("levenshtein(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
			if got := levenshtein(tt.b, tt.a); got != tt.want {
				t.Fatalf("levenshtein(%q, %q) = %d, want %d (not symmetric)", tt.b, tt.a, got, tt.want)
			}
		})
	}
}

func TestDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"dry", "dry-run", 4}, {"dr", "dry-run", 5}, {"josn", "json", 2}, {"YE", "yes", 1}, {"", "abc", 3}, {"café", "cafe", 1}} {
		if got := Distance(c.a, c.b); got != c.want {
			t.Errorf("Distance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
