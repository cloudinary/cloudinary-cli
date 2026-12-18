package clierr

import (
	"net/http"
	"strings"
	"testing"
)

func TestRequestID(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"32 hex characters", "0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef"},
		{"every allowed character", "Az09._:-", "Az09._:-"},
		{"one character", "a", "a"},
		{"128 characters", strings.Repeat("a", 128), strings.Repeat("a", 128)},
		{"empty", "", ""},
		{"129 characters", strings.Repeat("a", 129), ""},
		{"escape sequence", "abc\x1b[31m", ""},
		{"OSC title", "\x1b]0;owned\x07", ""},
		{"newline", "abc\ndef", ""},
		{"carriage return", "abc\r", ""},
		{"DEL", "abc\x7f", ""},
		{"C1 control", "abc\u009b", ""},
		{"bidi control", "abc\u202e", ""},
		{"space", "abc def", ""},
		{"leading space is not trimmed", " abc", ""},
		{"slash", "a/b", ""},
		{"at sign", "a@b", ""},
		{"asterisk", "****", ""},
		{"non-ASCII letter", "abcé", ""},
	}
	for _, c := range cases {
		if got := RequestID(c.in); got != c.want {
			t.Errorf("%s: RequestID(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestRequestIDFrom(t *testing.T) {
	const id = "8f14e45fceea167a5a36dedd4bea2543"
	set := func(name string, values ...string) http.Header {
		h := http.Header{}
		for _, v := range values {
			h.Add(name, v)
		}
		return h
	}
	cases := []struct {
		name string
		h    http.Header
		want string
	}{
		{"nil header", nil, ""},
		{"no header", http.Header{"Content-Type": {"application/json"}}, ""},
		{"canonical", set("X-Request-Id", id), id},
		{"set lower case", set("x-request-id", id), id},
		{"set upper case", set("X-REQUEST-ID", id), id},
		// A map built by hand keeps the name as written; it is still found.
		{"raw lower-case key", http.Header{"x-request-id": {id}}, id},
		{"raw mixed-case key", http.Header{"X-Request-ID": {id}}, id},
		{"repeated: the first", set("X-Request-Id", id, "other"), id},
		{"empty value", set("X-Request-Id", ""), ""},
		{"no values", http.Header{"X-Request-Id": {}}, ""},
		{"control characters dropped", set("X-Request-Id", "id\x1b[2J"), ""},
		{"too long dropped", set("X-Request-Id", strings.Repeat("f", 129)), ""},
	}
	for _, c := range cases {
		if got := RequestIDFrom(c.h); got != c.want {
			t.Errorf("%s: RequestIDFrom = %q, want %q", c.name, got, c.want)
		}
	}
}
