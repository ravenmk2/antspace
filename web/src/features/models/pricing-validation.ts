import type { ModelPricing, ModelRates } from "@/types/models";

const decimal = /^[0-9]{1,7}(\.[0-9]{1,8})?$/;
function validRates(rates: ModelRates) {
  return (
    decimal.test(rates.input) &&
    decimal.test(rates.output) &&
    [rates.cache_read, rates.cache_write, rates.cache_write_1h].every(
      (rate) => !rate || decimal.test(rate),
    )
  );
}

export function pricingError(value: ModelPricing | null) {
  if (!value) return "";
  if (
    value.currency === "USD" &&
    (!decimal.test(value.cny_per_usd ?? "") || !Number(value.cny_per_usd))
  )
    return "请输入大于 0 的美元兑人民币汇率";
  const hint =
    "请填写输入和输出单价，所有单价须为非负数，最多 7 位整数和 8 位小数";
  if (!validRates(value.base)) return hint;
  for (const [index, rule] of value.rules.entries()) {
    const prefix = "规则 " + (index + 1) + " · ";
    if (
      !Number.isInteger(rule.above_input_tokens) ||
      rule.above_input_tokens < 0 ||
      rule.above_input_tokens > 2000000
    )
      return prefix + "输入阈值应为 0 至 2,000,000 的整数";
    if (rule.start || rule.end) {
      if (!rule.start || !rule.end || rule.start === rule.end)
        return prefix + "请填写不同的开始和结束时间";
    } else if (!rule.above_input_tokens && rule.days === "all")
      return prefix + "请设置星期、时段或输入阈值";
    if (!validRates(rule.rates)) return prefix + hint;
  }
  return "";
}
