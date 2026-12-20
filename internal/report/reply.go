// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxReply is how many characters of an unclear reply the report keeps.
const MaxReply = 400

var (
	replyID     = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	replyHex    = regexp.MustCompile(`(?i)\b[0-9a-f]{8,}\b`)
	replyNumber = regexp.MustCompile(`\d[\d,.]*`)
)

// UnclearReply is the reply text the report keeps for an unclear answer,
// so people can see why it was unclear. Unless full is set (--debug=full),
// its data values are hidden: every number becomes
// "#" and every ID becomes "[id]", so a reply like "access to artifact
// 63acb575-... was denied" still reads, but no figure or ID leaves the run.
func UnclearReply(text string, full bool) string {
	text = strings.Join(strings.Fields(text), " ")
	if !full {
		text = replyID.ReplaceAllString(text, "[id]")
		text = replyHex.ReplaceAllStringFunc(text, func(s string) string {
			// A run of hex with a letter and a digit in it is an ID.
			if strings.ContainsAny(s, "0123456789") && strings.ContainsAny(strings.ToLower(s), "abcdef") {
				return "[id]"
			}
			return s
		})
		text = replyNumber.ReplaceAllStringFunc(text, func(s string) string {
			// Keep a sentence's full stop or comma after the number.
			end := strings.TrimRight(s, ",.")
			return "#" + s[len(end):]
		})
	}
	if utf8.RuneCountInString(text) > MaxReply {
		r := []rune(text)
		text = strings.TrimSpace(string(r[:MaxReply])) + "..."
	}
	return text
}
