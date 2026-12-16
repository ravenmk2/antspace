package models

import (
	"math/big"
	"regexp"
	"time"
)

// Pricing is copied to the call before dispatch. Rates are decimal amounts per
// million tokens. An empty optional rate inherits the ordinary input rate.
type Pricing struct {
	Currency  string      `json:"currency"`
	CNYPerUSD string      `json:"cny_per_usd,omitempty"`
	Timezone  string      `json:"timezone"`
	Base      Rates       `json:"base"`
	Rules     []PriceRule `json:"rules"`
}
type Rates struct {
	Input     string `json:"input"`
	Output    string `json:"output"`
	Read      string `json:"cache_read,omitempty"`
	Write     string `json:"cache_write,omitempty"`
	WriteHour string `json:"cache_write_1h,omitempty"`
}
type PriceRule struct {
	Days  string `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
	Above uint64 `json:"above_input_tokens"`
	Rates Rates  `json:"rates"`
}

var decimalRate = regexp.MustCompile(`^[0-9]{1,7}(\.[0-9]{1,8})?$`)

func (r Rates) valid() bool {
	for _, v := range []string{r.Read, r.Write, r.WriteHour} {
		if v != "" && !decimalRate.MatchString(v) {
			return false
		}
	}
	return decimalRate.MatchString(r.Input) && decimalRate.MatchString(r.Output)
}

func (p *Pricing) valid() bool {
	if p == nil {
		return true
	}
	switch p.Currency {
	case "USD":
		if !decimalRate.MatchString(p.CNYPerUSD) || rate(p.CNYPerUSD).Sign() == 0 {
			return false
		}
	case "CNY":
		if p.CNYPerUSD != "" {
			return false
		}
	default:
		return false
	}
	if len(p.Rules) > 16 || !p.Base.valid() || p.Timezone == "" || p.Timezone == "Local" || len(p.Timezone) > 64 {
		return false
	}
	if _, err := time.LoadLocation(p.Timezone); err != nil {
		return false
	}
	for _, r := range p.Rules {
		if !r.Rates.valid() || r.Above > 2000000 || (r.Days != "all" && r.Days != "weekdays" && r.Days != "weekends") {
			return false
		}
		if r.Start == "" && r.End == "" {
			if r.Days == "all" && r.Above == 0 {
				return false
			}
			continue
		}
		for _, v := range []string{r.Start, r.End} {
			if _, err := time.Parse("15:04", v); err != nil || len(v) != 5 {
				return false
			}
		}
		if r.Start == r.End {
			return false
		}
	}
	return true
}

func (r PriceRule) matches(at time.Time, input uint64) bool {
	if r.Above > 0 && input <= r.Above {
		return false
	}
	if r.Start != "" {
		clock := at.Format("15:04")
		if r.Start < r.End {
			if clock < r.Start || clock >= r.End {
				return false
			}
		} else if clock < r.End {
			// A window spanning midnight belongs to the day it started.
			at = at.AddDate(0, 0, -1)
		} else if clock < r.Start {
			return false
		}
	}
	weekend := at.Weekday() == time.Saturday || at.Weekday() == time.Sunday
	return r.Days == "all" || (r.Days == "weekends") == weekend
}

func rate(value string) *big.Rat {
	n, _ := new(big.Rat).SetString(value)
	return n
}

// EstimateCNY uses normalized total input, including cache reads and writes.
// Reject contradictory counters and amounts outside DECIMAL(20,8).
func (p *Pricing) EstimateCNY(at time.Time, input, output, read, write, hour uint64) (string, bool) {
	if p == nil || !p.valid() || read > input || write > input-read || hour > write {
		return "", false
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return "", false
	}
	rates := p.Base
	for _, r := range p.Rules {
		if r.matches(at.In(loc), input) {
			rates = r.Rates
			break
		}
	}
	if rates.Read == "" {
		rates.Read = rates.Input
	}
	if rates.Write == "" {
		rates.Write = rates.Input
	}
	if rates.WriteHour == "" {
		rates.WriteHour = rates.Write
	}
	total := new(big.Rat)
	add := func(tokens uint64, price string) {
		count := new(big.Rat).SetUint64(tokens)
		total.Add(total, count.Mul(count, rate(price)))
	}
	add(input-read-write, rates.Input)
	add(read, rates.Read)
	add(write-hour, rates.Write)
	add(hour, rates.WriteHour)
	add(output, rates.Output)
	if p.Currency == "USD" {
		total.Mul(total, rate(p.CNYPerUSD))
	}
	amount := total.Quo(total, big.NewRat(1000000, 1)).FloatString(8)
	return amount, len(amount) <= len("999999999999.99999999")
}
