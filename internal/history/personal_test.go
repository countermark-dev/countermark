// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package history

import "testing"

func TestLooksPersonal(t *testing.T) {
	personal := map[string][]string{
		"email":       {"ana@example.com", "first.last+tag@mail.example.co.uk"},
		"phone":       {"+44 20 7946 0958", "(555) 123-4567", "555-123-4567", "+1 415.555.0100", "07946 095 812"},
		"IBAN":        {"GB82 WEST 1234 5698 7654 32", "DE89370400440532013000"},
		"account":     {"12345678901", "000123456789"},
		"card (Luhn)": {"4111 1111 1111 1111", "4111-1111-1111-1111", "5500005555555559", "378282246310005"},
		"national ID": {"123-45-6789", "AB 12 34 56 C", "AB123456C"},
		"UUID":        {"123e4567-e89b-12d3-a456-426614174000", "123E4567E89B12D3A456426614174000"},
		"long digits": {"987654321", "ID 1234567890"},
	}
	for kind, vals := range personal {
		for _, v := range vals {
			if !LooksPersonal(v) {
				t.Errorf("%s %q isn't caught", kind, v)
			}
		}
	}
	// Near misses: values people filter by that only look a little like
	// the above. They're kept.
	for _, v := range []string{"Q1-2025", "UK-North", "FY2025", "2025-26", "2025-2026", "2025-01-01", "2025-01", "2025-01-01 00:00:00",
		"North", "SKU-1234", "Store 42", "2024-Q3", "100-200", "AB12CDE", "R-100", "EMEA", "Gold", "12345678", "1.5", "50%",
		"GB-LND-01", "true", "", "user", "@home", "a@b"} {
		if LooksPersonal(v) {
			t.Errorf("%q is taken for personal data", v)
		}
	}
}

func TestLuhn(t *testing.T) {
	if !luhn("4111111111111111") || luhn("4111111111111112") {
		t.Error("luhn")
	}
}
