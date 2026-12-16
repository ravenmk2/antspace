package agents

import (
	"encoding/json"

	"github.com/ravenmk2/antspace/internal/modelcore"
	"github.com/ravenmk2/antspace/internal/modules/models"
)

type EstimatedCost struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

type CostSummary struct {
	CNY    *string        `db:"cost_cny" json:"-"`
	Priced uint64         `db:"priced" json:"priced_call_count"`
	Cost   *EstimatedCost `db:"-" json:"estimated_cost"`
}

func (v *CostSummary) normalizeCost() {
	if v.CNY != nil {
		v.Cost = &EstimatedCost{Amount: *v.CNY, Currency: "CNY"}
	}
}

func (v ModelCallRow) cost() *EstimatedCost {
	if v.EstimatedCost == nil || v.CostCurrency == nil {
		return nil
	}
	return &EstimatedCost{Amount: *v.EstimatedCost, Currency: *v.CostCurrency}
}

func recordModelCost(call *ModelCallRow, raw map[string]int64) {
	if call.EstimatedCost != nil || call.InputTokens == nil || call.OutputTokens == nil || len(call.PricingSnapshot) == 0 {
		return
	}
	var p *models.Pricing
	if json.Unmarshal(call.PricingSnapshot, &p) != nil || p == nil {
		return
	}
	var read, write, hour uint64
	if call.CacheReadTokens != nil {
		read = *call.CacheReadTokens
	}
	if call.CacheWriteTokens != nil {
		write = *call.CacheWriteTokens
	}
	if modelcore.Protocol(call.Protocol) == modelcore.AnthropicMessages {
		hour = uint64(max(0, raw["cache_creation.ephemeral_1h_input_tokens"]))
	}
	amount, ok := p.EstimateCNY(call.CreatedAt, *call.InputTokens, *call.OutputTokens, read, write, hour)
	if ok {
		currency := "CNY"
		call.EstimatedCost, call.CostCurrency = &amount, &currency
	}
}
