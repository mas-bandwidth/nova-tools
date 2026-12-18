package main

// redactAll is the proposed replacement for the literal-only redaction nexus_secrets exec applies to what a command
// prints (nexus tools/secrets store_exec.go redact, which replaces each handed value as-is and nothing else). It also
// masks the forms a command most often prints a value in without meaning to leak it: base64 (standard and URL
// alphabets, padded or not, at any byte offset in a longer encoded stream), hex (lower and upper case), percent-encoding,
// and any of those broken across lines or spaces (fold, a PEM body, CRLF conversion, a terminal wrap).
//
// It stays hygiene, not a wall: a command that means to leak a value can always transform it some other way (reverse
// it, xor it, print one character per call, write it to a file it can read later, send it over the network, or answer a
// yes/no question in its exit status). The wall and the grant decide who may run exec at all; redaction only keeps an
// honest command's output from carrying a value into a transcript.

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
)

// redactMinEncoded is the shortest value whose encoded forms are masked: below it a short base64 or hex run would match
// ordinary output (a guess, unmeasured: 8 bytes is 11 base64 characters, 16 hex digits).
const redactMinEncoded = 8

// isSpace is what a printed value may be broken by: a line end or a space or tab.
func isSpace(c byte) bool { return c == '\n' || c == '\r' || c == ' ' || c == '\t' }

// stripSpace drops every isSpace byte from s.
func stripSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x80 && isSpace(byte(r)) {
			return -1
		}
		return r
	}, s)
}

// base64Cores are the base64 characters that depend on value's bytes alone when value sits at byte offset 0, 1 or 2 of
// a longer encoded stream, in each alphabet: the characters it shares with its neighbours are left out.
func base64Cores(value string) []string {
	var cores []string
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for k := 0; k < 3; k++ {
			s := enc.EncodeToString(append(make([]byte, k), value...))
			n := k + len(value)
			start := []int{0, 2, 3}[k]
			end := n / 3 * 4
			if r := n % 3; r > 0 {
				end += r // r leftover bytes fix r characters of the last group (6 bits each, from the left)
			}
			if end > start {
				cores = append(cores, s[start:end])
			}
		}
	}
	return cores
}

// forms are the strings value may be printed as, whitespace stripped, longest first; the value itself always.
func forms(value string) []string {
	out := []string{stripSpace(value)}
	if len(value) >= redactMinEncoded {
		out = append(out, base64Cores(value)...)
		h := hex.EncodeToString([]byte(value))
		out = append(out, h, strings.ToUpper(h), url.QueryEscape(value), url.PathEscape(value))
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(out)
}

// redactAll replaces each handed value in text, in any of its forms and broken across whitespace, with <NAME>.
// Longer forms win where two overlap.
func redactAll(text string, values map[string]string) string {
	// the text with whitespace removed, and where each of its bytes was in text
	var flat []byte
	var at []int
	for i := 0; i < len(text); i++ {
		if !isSpace(text[i]) {
			flat = append(flat, text[i])
			at = append(at, i)
		}
	}
	type span struct {
		from, to int // in text, to exclusive
		name     string
	}
	var spans []span
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if values[name] == "" {
			continue
		}
		for _, f := range forms(values[name]) {
			if f == "" {
				continue
			}
			for off := 0; ; {
				i := strings.Index(string(flat[off:]), f)
				if i < 0 {
					break
				}
				i += off
				spans = append(spans, span{at[i], at[i+len(f)-1] + 1, name})
				off = i + len(f)
			}
		}
	}
	if len(spans) == 0 {
		return text
	}
	// longest first, then leftmost; a span that overlaps one already kept is dropped
	slices.SortFunc(spans, func(a, b span) int {
		if d := (b.to - b.from) - (a.to - a.from); d != 0 {
			return d
		}
		return a.from - b.from
	})
	var kept []span
	for _, s := range spans {
		if !slices.ContainsFunc(kept, func(k span) bool { return s.from < k.to && k.from < s.to }) {
			kept = append(kept, s)
		}
	}
	slices.SortFunc(kept, func(a, b span) int { return a.from - b.from })
	var b strings.Builder
	last := 0
	for _, s := range kept {
		b.WriteString(text[last:s.from])
		b.WriteString("<" + s.name + ">")
		last = s.to
	}
	b.WriteString(text[last:])
	return b.String()
}
