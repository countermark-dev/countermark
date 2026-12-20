// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlm

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// MaxRows is the most rows one query may return.
const MaxRows = 100000

// DB runs each query in a transaction that is always rolled back, so even a
// query that got past the read-only check can't keep a change. With
// readOnly set the transaction is also read-only, for drivers that support
// it (Postgres). SQL Server's driver doesn't.
func DB(db *sql.DB, readOnly bool) Runner {
	return func(ctx context.Context, text string) (*model.ResultTable, error) {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback() }()
		rows, err := tx.QueryContext(ctx, text)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		return Scan(rows)
	}
}

// Scan reads rows into a result table.
func Scan(rows *sql.Rows) (*model.ResultTable, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	t := &model.ResultTable{Columns: cols}
	// Some drivers return exact numbers as text: pgx gives numeric as a
	// string. Text in a numeric column is read as a number.
	numeric := make([]bool, len(cols))
	if types, err := rows.ColumnTypes(); err == nil {
		for i, ct := range types {
			numeric[i] = numericType(ct.DatabaseTypeName())
		}
	}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make([]model.Value, len(cols))
		for i, v := range vals {
			row[i] = Value(v)
			if numeric[i] && row[i].Num == nil && row[i].Text != "" {
				if n, err := strconv.ParseFloat(strings.TrimSpace(row[i].Text), 64); err == nil {
					row[i] = model.Value{Num: &n}
				}
			}
		}
		t.Rows = append(t.Rows, row)
		if len(t.Rows) > MaxRows {
			return nil, fmt.Errorf("the query returned more than %d rows", MaxRows)
		}
	}
	return t, rows.Err()
}

func numericType(name string) bool {
	switch strings.ToUpper(name) {
	case "NUMERIC", "DECIMAL", "MONEY", "SMALLMONEY", "BIGNUMERIC", "INT8", "INT4", "INT2", "FLOAT4", "FLOAT8":
		return true
	}
	return false
}

// Value turns what a driver returned into a number or text.
func Value(v any) model.Value {
	f := func(x float64) model.Value { return model.Value{Num: &x} }
	switch x := v.(type) {
	case nil:
		return model.Value{}
	case int64:
		return f(float64(x))
	case int32:
		return f(float64(x))
	case int16:
		return f(float64(x))
	case int8:
		return f(float64(x))
	case int:
		return f(float64(x))
	case uint8:
		return f(float64(x))
	case uint16:
		return f(float64(x))
	case uint32:
		return f(float64(x))
	case uint64:
		return f(float64(x))
	case float64:
		return f(x)
	case float32:
		return f(float64(x))
	case bool:
		return model.Value{Text: strconv.FormatBool(x)}
	case time.Time:
		return model.Value{Text: x.UTC().Format("2006-01-02T15:04:05")}
	case []byte:
		// decimal, numeric and money often come back as text bytes
		if n, err := strconv.ParseFloat(strings.TrimSpace(string(x)), 64); err == nil {
			return f(n)
		}
		return model.Value{Text: string(x)}
	case string:
		return model.Value{Text: x}
	case fmt.Stringer:
		s := x.String()
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return f(n)
		}
		return model.Value{Text: s}
	}
	return model.Value{Text: fmt.Sprint(v)}
}
