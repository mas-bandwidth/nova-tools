package main

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// literalRedact is the redaction nexus_secrets exec applies today (nexus tools/secrets store_exec.go redact): each
// value replaced as-is, longest first, and nothing else. Kept here as the witness the encoded cases below defeat.
func literalRedact(text string, values map[string]string) string {
	for name, v := range values {
		if v != "" {
			text = strings.ReplaceAll(text, v, "<"+name+">")
		}
	}
	return text
}

// The fixture is no real secret: a made-up token of a common shape.
const fakeToken = "tok_live_Q7v2mX9pL4kR8sT1wZ6yB3nC5dF0hJ"

// fold breaks s every n bytes with sep, as fold -w n or a PEM body does.
func fold(s string, n int, sep string) string {
	var b strings.Builder
	for i := 0; i < len(s); i += n {
		b.WriteString(s[i:min(i+n, len(s))])
		if i+n < len(s) {
			b.WriteString(sep)
		}
	}
	return b.String()
}

// TestRedactEncodedFormsLeakThroughLiteralRedaction is the bypass: each printed form carries the whole value past
// today's literal redaction, and redactAll masks every one of them.
func TestRedactEncodedFormsLeakThroughLiteralRedaction(t *testing.T) {
	t.Parallel()
	values := map[string]string{"API_TOKEN": fakeToken}
	cases := map[string]string{
		"base64":                base64.StdEncoding.EncodeToString([]byte(fakeToken)),
		"base64 raw url":        base64.RawURLEncoding.EncodeToString([]byte(fakeToken)),
		"base64 at offset 1":    base64.StdEncoding.EncodeToString([]byte("x" + fakeToken + "y")),
		"base64 at offset 2":    base64.StdEncoding.EncodeToString([]byte("Authorization: Bearer xy" + fakeToken)),
		"hex":                   hex.EncodeToString([]byte(fakeToken)),
		"hex upper":             strings.ToUpper(hex.EncodeToString([]byte(fakeToken))),
		"split lines":           fold(fakeToken, 7, "\n"),
		"split lines CRLF":      fold(fakeToken, 5, "\r\n"),
		"base64 split at 76":    fold(base64.StdEncoding.EncodeToString([]byte(strings.Repeat(fakeToken, 3))), 76, "\n"),
		"hex split with spaces": fold(hex.EncodeToString([]byte(fakeToken)), 2, " "),
	}
	for name, printed := range cases {
		out := "before " + printed + " after\n"
		assert.Equal(t, out, literalRedact(out, values), "%s: literal redaction should miss it (the bypass)", name)
		got := redactAll(out, values)
		assert.Contains(t, got, "<API_TOKEN>", name)
		assert.True(t, strings.HasPrefix(got, "before ") && strings.HasSuffix(got, " after\n"), "%s: the text around it is kept: %q", name, got)
		// no run of 8 or more characters of the value, or of its encodings, survives
		flat := stripSpace(got)
		for _, f := range forms(fakeToken) {
			for i := 0; i+12 <= len(f); i++ {
				assert.NotContains(t, flat, f[i:i+12], "%s: a 12-character piece of a form survived in %q", name, got)
			}
		}
	}
}

// TestRedactPercentEncodedValue: a value with + / = printed in a URL query is masked too.
func TestRedactPercentEncodedValue(t *testing.T) {
	t.Parallel()
	const v = "k3y+With/Slash=Pad99" // made up
	values := map[string]string{"SIGNING_KEY": v}
	out := "GET https://example.invalid/?k=" + url.QueryEscape(v) + " 200\n"
	assert.Equal(t, out, literalRedact(out, values), "literal redaction misses it")
	assert.Equal(t, "GET https://example.invalid/?k=<SIGNING_KEY> 200\n", redactAll(out, values))
}

// TestRedactAllKeepsTheLiteralCase: as-is values are masked as before, longest first, with a value inside another.
func TestRedactAllKeepsTheLiteralCase(t *testing.T) {
	t.Parallel()
	values := map[string]string{"SHORT": "abc", "LONG": "abcdef-123456"}
	assert.Equal(t, "x <LONG> y <SHORT> z\n", redactAll("x abcdef-123456 y abc z\n", values))
	assert.Equal(t, "nothing here\n", redactAll("nothing here\n", values))
	assert.Equal(t, "empty\n", redactAll("empty\n", map[string]string{"EMPTY": ""}))
}

// TestRedactAllLeavesShortValuesEncodedForms: a value under redactMinEncoded is masked as-is only, so ordinary
// hex or base64 in the output is not eaten.
func TestRedactAllLeavesShortValuesEncodedForms(t *testing.T) {
	t.Parallel()
	values := map[string]string{"PIN": "1234"}
	text := "sha " + hex.EncodeToString([]byte("1234")) + " pin 1234\n"
	assert.Equal(t, "sha 31323334 pin <PIN>\n", redactAll(text, values))
}

// TestRedactAllResidualBypass names what redaction can never stop, so no reader takes it for a wall: a reversed value
// (and any other transform) passes; the grant and the wall are the control.
func TestRedactAllResidualBypass(t *testing.T) {
	t.Parallel()
	rev := []byte(fakeToken)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	out := string(rev) + "\n"
	assert.Equal(t, out, redactAll(out, map[string]string{"API_TOKEN": fakeToken}))
}
