// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package history

import (
	"regexp"
	"strings"
)

var (
	emailLike = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[A-Za-z]{2,}$`)
	uuidLike  = regexp.MustCompile(`^[0-9A-Fa-f]{8}-?[0-9A-Fa-f]{4}-?[0-9A-Fa-f]{4}-?[0-9A-Fa-f]{4}-?[0-9A-Fa-f]{12}$`)
	// ibanLike is two letters, two check digits and 11 to 30 letters or
	// digits, with spaces taken out.
	ibanLike = regexp.MustCompile(`^[A-Z]{2}[0-9]{2}[A-Z0-9]{11,30}$`)
	// ssnLike is a US social security number.
	ssnLike = regexp.MustCompile(`^[0-9]{3}-[0-9]{2}-[0-9]{4}$`)
	// ninoLike is a UK national insurance number.
	ninoLike = regexp.MustCompile(`^[A-CEGHJ-PR-TW-Za-ceghj-pr-tw-z]{2}\s?[0-9]{2}\s?[0-9]{2}\s?[0-9]{2}\s?[A-Da-d]$`)
	// phoneLike is a phone number: digits with the spaces, dots, dashes and
	// brackets people write them with, and maybe a + in front.
	phoneLike = regexp.MustCompile(`^\+?\(?[0-9][0-9 ().\-]{5,}[0-9]$`)
	// dateLike values are periods, not people: 2025-01-01, 2025-01,
	// 2025-2026, 2025/26.
	dateLike = regexp.MustCompile(`^[0-9]{4}([-/.][0-9]{1,4}){0,2}([ T][0-9:.]+)?$`)
)

// LooksPersonal reports whether a filter value looks like it names or
// reaches a person or an account: an email address, a phone number, an
// IBAN or account number, a card number, a national ID, a UUID, or any
// long run of digits. Such a value is never put in a question, whatever
// column it came from.
func LooksPersonal(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	compact := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(v))
	switch {
	case emailLike.MatchString(v), uuidLike.MatchString(v), ssnLike.MatchString(v), ninoLike.MatchString(v):
		return true
	case ibanLike.MatchString(compact) && digits(compact) >= 8:
		return true
	}
	if dateLike.MatchString(v) {
		return false
	}
	d := digits(v)
	if d >= 13 && d <= 19 && onlyDigitsAndSeparators(v) && luhn(v) {
		return true // a card number
	}
	if d >= 9 && longestDigitRun(v) >= 9 {
		return true // an account number, a phone number written without spaces, an ID
	}
	if phoneLike.MatchString(v) && (d >= 10 || strings.HasPrefix(v, "+") && d >= 8) {
		return true
	}
	return false
}

func digits(s string) int {
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n
}

func longestDigitRun(s string) int {
	longest, cur := 0, 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			cur++
			longest = max(longest, cur)
		} else {
			cur = 0
		}
	}
	return longest
}

func onlyDigitsAndSeparators(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r == ' ' || r == '-') {
			return false
		}
	}
	return true
}

// luhn checks the digits of s with the Luhn sum card numbers carry.
func luhn(s string) bool {
	sum, double := 0, false
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		n := int(c - '0')
		if double {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		double = !double
	}
	return sum%10 == 0
}
