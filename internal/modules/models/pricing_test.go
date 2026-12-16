package models

import (
	"math"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestPricingRules(t *testing.T) {
	base := Rates{Input: "1", Output: "3"}
	p := Pricing{Currency: "CNY", Timezone: "Asia/Shanghai", Base: base, Rules: []PriceRule{
		{Days: "weekdays", Start: "09:00", End: "12:00", Above: 100, Rates: Rates{Input: "3", Output: "6"}},
		{Days: "weekdays", Start: "09:00", End: "12:00", Rates: Rates{Input: "2", Output: "4"}},
		{Days: "weekdays", Start: "23:00", End: "01:00", Rates: Rates{Input: "0", Output: "0"}},
	}}
	for _, tc := range []struct {
		at    string
		input uint64
		want  string
	}{
		{"2026-12-11T01:00:00Z", 100, "0.00024000"},
		{"2026-12-11T01:00:00Z", 101, "0.00036300"},
		{"2026-12-11T04:00:00Z", 101, "0.00013100"},
		{"2026-12-11T16:00:00Z", 101, "0.00000000"},
		{"2026-12-11T17:00:00Z", 101, "0.00013100"},
		{"2026-12-12T01:00:00Z", 101, "0.00013100"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := p.EstimateCNY(at, tc.input, 10, 0, 0, 0); !ok || got != tc.want {
			t.Errorf("%s input %d: got %q, want %q", tc.at, tc.input, got, tc.want)
		}
	}
}

func TestPricingCountersAndLimits(t *testing.T) {
	p := Pricing{Currency: "USD", CNYPerUSD: "7.2", Timezone: "UTC", Base: Rates{Input: "1", Output: "2", Read: "0.1", Write: "1.25", WriteHour: "2"}}
	at := time.Now()
	// 500 regular, 300 read, 150 short write, 50 long write, 100 output.
	if got, ok := p.EstimateCNY(at, 1000, 100, 300, 200, 50); !ok || got != "0.00732600" {
		t.Fatal(got)
	}
	p.Base = Rates{Input: "1", Output: "2"}
	if got, ok := p.EstimateCNY(at, 1000, 100, 300, 200, 50); !ok || got != "0.00864000" {
		t.Fatal(got)
	}
	for _, counts := range [][3]uint64{{1001, 0, 0}, {999, 2, 0}, {0, 1, 2}} {
		if _, ok := p.EstimateCNY(at, 1000, 0, counts[0], counts[1], counts[2]); ok {
			t.Fatal("inconsistent counters", counts)
		}
	}
	if _, ok := p.EstimateCNY(at, math.MaxUint64, 0, 0, 0, 0); ok {
		t.Fatal("amount overflow")
	}
	for _, invalid := range []string{"", "-1", "0.000000001", "1e3", "1/2", "10000000"} {
		p.Base.Output = invalid
		if p.valid() {
			t.Errorf("accepted price %q", invalid)
		}
	}
	p.Base.Output = "1"
	p.CNYPerUSD = "0"
	if p.valid() {
		t.Fatal("zero exchange rate")
	}
	p.CNYPerUSD = "7"
	for _, rule := range []PriceRule{
		{Days: "all"}, {Days: "all", Start: "09:00"}, {Days: "all", Start: "09:00", End: "09:00"},
		{Days: "weekends", Above: 2000001}, {Days: "invalid"},
	} {
		rule.Rates = p.Base
		p.Rules = []PriceRule{rule}
		if p.valid() {
			t.Errorf("accepted rule %+v", rule)
		}
	}
}
