// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package demo is the built-in sample: a sales model, its data, example
// queries, a question file, an in-process engine and a sample agent built to
// make common mistakes. It needs no network and no accounts.
package demo

import (
	"math"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"
)

// Clock is "today" inside the demo, so relative questions like "last month" give the same answer everywhere.
var Clock = time.Date(2027, 2, 3, 9, 14, 0, 0, time.UTC)

var (
	firstDay = time.Date(2023, 4, 1, 0, 0, 0, 0, time.UTC)
	lastDay  = time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
)

// FiscalStart is the month the sample company's fiscal year starts in.
const FiscalStart = 4

var categories = []struct {
	name                 string
	priceLo, priceHi     float64
	costRatio, returnPct float64
	weight               float64
	products             int
	summer               float64 // how much sales rise in spring and summer
}{
	{"Bikes", 650, 2400, 0.66, 0.012, 0.16, 8, 0.55},
	{"Helmets", 40, 140, 0.45, 0.034, 0.17, 6, 0.30},
	{"Clothing", 25, 160, 0.50, 0.041, 0.19, 7, 0.10},
	{"Accessories", 9, 70, 0.38, 0.009, 0.20, 6, 0.05},
	{"Gloves", 15, 55, 0.41, 0.029, 0.15, 5, -0.20},
	{"Locks", 22, 95, 0.43, 0.022, 0.13, 4, 0.15},
}

var countries = []struct {
	name   string
	weight float64
}{
	{"United States", 0.33}, {"United Kingdom", 0.18}, {"Canada", 0.15},
	{"Germany", 0.13}, {"France", 0.11}, {"Australia", 0.10},
}

const customerCount = 9000

// line is one order line. Money is kept in cents to stay exact.
type line struct {
	order    int32
	customer int32
	product  int16
	category uint8
	country  uint8
	year     int16
	month    int8
	day      int8
	qty      int16
	returned int16
	price    int64 // cents per unit
	discount int64 // cents for the line
	cost     int64 // cents for the line
}

// Dataset is the sample company's sales.
type Dataset struct {
	lines             []line
	orders            int
	customerCountry   []uint8
	productCategory   []uint8
	productNames      []string
	firstProductOfCat []int
}

var (
	dataOnce sync.Once
	data     *Dataset
)

// Data returns the sample dataset, built once from a fixed seed.
func Data() *Dataset {
	dataOnce.Do(func() { data = build() })
	return data
}

func build() *Dataset {
	r := rand.New(rand.NewPCG(20270203, 7))
	d := &Dataset{}

	// Customers and the country each one lives in.
	d.customerCountry = make([]uint8, customerCount)
	for i := range d.customerCountry {
		d.customerCountry[i] = uint8(pickWeighted(r, len(countries), func(j int) float64 { return countries[j].weight }))
	}
	// Products.
	for ci, c := range categories {
		d.firstProductOfCat = append(d.firstProductOfCat, len(d.productCategory))
		for p := 0; p < c.products; p++ {
			d.productCategory = append(d.productCategory, uint8(ci))
			d.productNames = append(d.productNames, c.name+" "+strconv.Itoa(p+1))
		}
	}

	order := int32(0)
	days := int(lastDay.Sub(firstDay).Hours()/24) + 1
	for di := 0; di < days; di++ {
		day := firstDay.AddDate(0, 0, di)
		m := int(day.Month())
		// Growth of about 14% a year, busier at weekends and in November.
		growth := math.Pow(1.14, day.Sub(firstDay).Hours()/24/365)
		base := 24.0 * growth
		if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday {
			base *= 1.25
		}
		if m == 11 {
			base *= 1.35
		}
		n := poisson(r, base)
		for o := 0; o < n; o++ {
			order++
			cust := int32(r.IntN(customerCount))
			linesInOrder := 1 + r.IntN(3)
			for l := 0; l < linesInOrder; l++ {
				season := math.Sin(float64(m-1)/12*2*math.Pi - math.Pi/2) // low in January, high in July
				ci := pickWeighted(r, len(categories), func(j int) float64 {
					return categories[j].weight * (1 + categories[j].summer*season*0.6)
				})
				c := categories[ci]
				prod := d.firstProductOfCat[ci] + r.IntN(c.products)
				// Each product has a fixed price inside its category's range.
				pr := c.priceLo + (c.priceHi-c.priceLo)*float64((prod*7919)%97)/96
				price := int64(math.Round(pr*100)) - 1 // prices end in .99
				qty := int16(1)
				if ci != 0 && r.Float64() < 0.3 {
					qty = int16(2 + r.IntN(3))
				}
				gross := price * int64(qty)
				// Discounts: about 4% on average, deeper in November and December.
				dr := r.Float64() * 0.07
				if m == 11 || m == 12 {
					dr += 0.06 * r.Float64()
				}
				if r.Float64() < 0.55 {
					dr = 0
				}
				disc := int64(math.Round(float64(gross) * dr))
				// Cost moves with the season too: supplier prices rise in spring.
				costRatio := c.costRatio * (1 + 0.12*math.Sin(float64(m)/12*2*math.Pi))
				cost := int64(math.Round(float64(gross) * costRatio))
				var ret int16
				for q := int16(0); q < qty; q++ {
					if r.Float64() < c.returnPct {
						ret++
					}
				}
				d.lines = append(d.lines, line{
					order: order, customer: cust, product: int16(prod), category: uint8(ci),
					country: d.customerCountry[cust], year: int16(day.Year()), month: int8(m), day: int8(day.Day()),
					qty: qty, returned: ret, price: price, discount: disc, cost: cost,
				})
			}
		}
	}
	d.orders = int(order)
	return d
}

func pickWeighted(r *rand.Rand, n int, w func(int) float64) int {
	total := 0.0
	for i := 0; i < n; i++ {
		total += w(i)
	}
	x := r.Float64() * total
	for i := 0; i < n; i++ {
		x -= w(i)
		if x < 0 {
			return i
		}
	}
	return n - 1
}

// poisson draws a whole number with the given mean (Knuth for small means, normal for large).
func poisson(r *rand.Rand, mean float64) int {
	if mean > 30 {
		v := int(math.Round(mean + math.Sqrt(mean)*r.NormFloat64()))
		if v < 0 {
			return 0
		}
		return v
	}
	l, k, p := math.Exp(-mean), 0, 1.0
	for {
		k++
		p *= r.Float64()
		if p <= l {
			return k - 1
		}
	}
}

func fiscalYear(year, month int) int {
	if month >= FiscalStart {
		return year + 1
	}
	return year
}

func fiscalQuarter(month int) int { return ((month-FiscalStart+12)%12)/3 + 1 }

func quarter(month int) int { return (month-1)/3 + 1 }
