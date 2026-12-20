// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package snowflake_test

import (
	"context"
	"errors"
	"testing"

	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/snowflake/snowflaketest"
)

// A statement that writes is refused before it's sent, including SQL that
// Cortex Analyst wrote, which Countermark runs again to check it.
func TestExecuteRefusesWrites(t *testing.T) {
	f := snowflaketest.New(t)
	c := client(f)
	for _, q := range []string{"DROP TABLE sales", "SELECT 1; DELETE FROM sales"} {
		_, err := c.Execute(context.Background(), q)
		var e *readonly.Error
		if !errors.As(err, &e) {
			t.Fatalf("%s: got %v, want a readonly refusal", q, err)
		}
	}
}
