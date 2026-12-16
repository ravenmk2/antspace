package agents

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ravenmk2/antspace/internal/modelcore"
)

func TestRecordModelCost(t *testing.T) {
	in, out, read, write := int64(1000), int64(100), int64(300), int64(200)
	usage := modelcore.Usage{InputTokens: &in, OutputTokens: &out, CacheReadTokens: &read, CacheWriteTokens: &write, RawNumericFields: map[string]int64{"cache_creation.ephemeral_1h_input_tokens": 50}}
	call := ModelCallRow{Protocol: string(modelcore.AnthropicMessages), CreatedAt: time.Now()}
	recordModelUsage(nil, &call, usage)
	if call.cost() != nil {
		t.Fatal("missing price must not count as free")
	}
	call.PricingSnapshot = json.RawMessage(`{"currency":"CNY","timezone":"UTC","base":{"input":"1","output":"2","cache_read":"0.1","cache_write":"1.25","cache_write_1h":"2"}}`)
	recordModelUsage(nil, &call, modelcore.Usage{InputTokens: &in})
	if call.cost() != nil {
		t.Fatal("partial usage must not count as free")
	}
	recordModelUsage(nil, &call, usage)
	cost := call.cost()
	if cost == nil || cost.Currency != "CNY" || cost.Amount != "0.00101750" {
		t.Fatalf("unexpected cost: %+v", cost)
	}
}
