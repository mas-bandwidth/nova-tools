package main

import "regexp"

// secretPatterns are credential shapes with a fixed prefix and a length no ordinary text has,
// so a match is worth stopping a release for. A finding names the pattern, never the text.
var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"github-token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}`)},
	{"github-fine-grained-token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{50,}`)},
	{"aws-access-key-id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"private-key", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)},
	{"age-secret-key", regexp.MustCompile(`AGE-SECRET-KEY-1[02-9AC-HJ-NP-Z]{50,}`)},
	{"slack-token", regexp.MustCompile(`\bxox[abpr]-[0-9A-Za-z-]{10,}`)},
	{"anthropic-key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`)},
	{"openai-project-key", regexp.MustCompile(`\bsk-proj-[A-Za-z0-9_-]{20,}`)},
	{"openai-key", regexp.MustCompile(`\bsk-[A-Za-z0-9]{32,}\b`)},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"stripe-live-key", regexp.MustCompile(`\b[rs]k_live_[0-9A-Za-z]{20,}`)},
}

// finding is one added line that matches a pattern.
type finding struct {
	commit, file string
	line         int
	pattern      string
}

// scan returns a finding for each pattern each added line matches.
func scan(lines []addedLine) []finding {
	var out []finding
	for _, l := range lines {
		for _, p := range secretPatterns {
			if p.re.MatchString(l.text) {
				out = append(out, finding{l.commit, l.file, l.line, p.name})
			}
		}
	}
	return out
}
