import { expect, it } from "vitest";
import { summarizeTurnUsage } from "@/features/agents/chat/turn-usage";
import { costRows } from "@/features/agents/chat/usage-cost";
import type { ModelCallMetadata } from "@/types/agents";

function call(
  input: string | null,
  output: string | null,
  read: string | null,
  amount?: string,
): ModelCallMetadata {
  return {
    estimated_cost: amount ? { amount, currency: "CNY" } : null,
    usage: {
      input_tokens: input,
      output_tokens: output,
      cache_read_tokens: read,
      cache_write_tokens: null,
    },
    usage_completeness: input === null ? "unknown" : "partial",
  } as ModelCallMetadata;
}
it("sums large counters exactly and weights cache hits only over valid request pairs", () => {
  const total = summarizeTurnUsage([
    call("9007199254740992", "7", "4503599627370496"),
    call(null, "3", null),
    call("1", null, "2"),
  ]);
  expect(total.input_tokens).toBe("9007199254740993");
  expect(total.output_tokens).toBe("10");
  expect(total.cache_write_tokens).toBeNull();
  expect(total.cacheHit).toBe(50);
  expect(total.covered).toBe(1);
  expect(total.partial).toBe(true);
});
it("sums persisted costs exactly across retries, including zero-priced calls", () => {
  const total = summarizeTurnUsage([
    call("1", "2", null, "999999999999.99999999"),
    call("1", "2", null, "0.00000002"),
    call("1", "2", null, "0.00000000"),
    call("1", "2", null),
  ]);
  expect(total.estimated_cost).toEqual({
    currency: "CNY",
    amount: "1000000000000.00000001",
  });
  expect(costRows(total, "本轮估算费用")).toEqual([
    ["本轮估算费用", "¥1000000000000.00000001（部分）"],
    ["计费覆盖", "3 / 4 次"],
  ]);
});
it.each([
  [[], "¥0.00", "0 / 0 次"],
  [[call(null, null, null)], "—", "0 / 1 次"],
  [[call("1", "1", null, "0.00000000")], "¥0.00", "1 / 1 次"],
  [[call("1", "1", null, "0.00000001")], "¥0.00000001", "1 / 1 次"],
  [[call("1", "1", null, "1.20000000")], "¥1.20", "1 / 1 次"],
] as const)("formats coverage and cost for %j", (calls, amount, coverage) => {
  expect(costRows(summarizeTurnUsage([...calls]), "本轮估算费用")).toEqual([
    ["本轮估算费用", amount],
    ["计费覆盖", coverage],
  ]);
});
it("does not turn missing usage into zero", () => {
  expect(summarizeTurnUsage([call(null, null, null)]).input_tokens).toBeNull();
  expect(summarizeTurnUsage([call("0", "0", "0")]).input_tokens).toBe("0");
});
