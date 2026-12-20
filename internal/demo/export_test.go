// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package demo

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestExportCSV writes the sample data as CSV files, for giving a real agent
// the same data in a live test. It runs only when CM_DEMO_CSV names a folder.
func TestExportCSV(t *testing.T) {
	dir := os.Getenv("CM_DEMO_CSV")
	if dir == "" {
		t.Skip("set CM_DEMO_CSV to a folder to write the sample data as CSV")
	}
	d := Data()
	write := func(name string, header []string, rows func(add func(...string))) {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		w := csv.NewWriter(f)
		_ = w.Write(header)
		rows(func(v ...string) { _ = w.Write(v) })
		w.Flush()
		if err := w.Error(); err != nil {
			t.Fatal(err)
		}
	}
	cents := func(c int64) string { return fmt.Sprintf("%.2f", float64(c)/100) }
	write("sales.csv", []string{"OrderID", "OrderDate", "CustomerKey", "ProductKey", "Quantity", "SalesAmount", "DiscountAmount", "TotalCost", "ReturnQuantity"}, func(add func(...string)) {
		for _, l := range d.lines {
			add(fmt.Sprint(l.order), fmt.Sprintf("%04d-%02d-%02d", l.year, l.month, l.day), fmt.Sprint(l.customer), fmt.Sprint(l.product),
				fmt.Sprint(l.qty), cents(l.price*int64(l.qty)), cents(l.discount), cents(l.cost), fmt.Sprint(l.returned))
		}
	})
	write("customer.csv", []string{"CustomerKey", "Country"}, func(add func(...string)) {
		for k, c := range d.customerCountry {
			add(fmt.Sprint(k), countries[c].name)
		}
	})
	write("product.csv", []string{"ProductKey", "ProductName", "Category"}, func(add func(...string)) {
		for k, c := range d.productCategory {
			add(fmt.Sprint(k), d.productNames[k], categories[c].name)
		}
	})
}
