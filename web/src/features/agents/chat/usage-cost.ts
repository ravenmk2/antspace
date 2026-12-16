import type { ModelCallMetadata, UsageTotals } from "@/types/agents";

type CostSummary = Pick<
  UsageTotals,
  "model_call_count" | "priced_call_count" | "estimated_cost"
>;

// Sum the persisted DECIMAL(20,8) values without rounding individual calls.
export function summarizeCallCosts(calls: ModelCallMetadata[]): CostSummary {
  let total = 0n;
  let priced = 0;
  for (const { estimated_cost: cost } of calls) {
    if (cost?.currency !== "CNY") continue;
    const [whole, fraction = ""] = cost.amount.split(".");
    total += BigInt(whole + fraction.padEnd(8, "0"));
    priced++;
  }
  const digits = total.toString().padStart(9, "0");
  return {
    model_call_count: calls.length,
    priced_call_count: priced,
    estimated_cost: priced
      ? {
          currency: "CNY",
          amount: `${digits.slice(0, -8)}.${digits.slice(-8)}`,
        }
      : null,
  };
}

export function costRows(
  {
    estimated_cost: cost,
    priced_call_count: priced,
    model_call_count: calls,
  }: CostSummary,
  label: "会话估算费用" | "本轮估算费用",
) {
  let amount = calls === 0 ? "¥0.00" : "—";
  if (cost?.currency === "CNY") {
    const [whole, fraction = ""] = cost.amount.split(".");
    amount = `¥${whole}.${fraction.replace(/0+$/, "").padEnd(2, "0")}`;
    if (priced < calls) amount += "（部分）";
  }
  return [
    [label, amount],
    ["计费覆盖", `${priced} / ${calls} 次`],
  ];
}
