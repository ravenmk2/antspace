import { useState } from "react";
import { ArrowDown, ArrowUp, Plus } from "lucide-react";
import { Button } from "@/components/button";
import { Field, Input, SearchableSelect, Select } from "@/components/fields";
import { Switch } from "@/components/ui/switch";
import type { ModelPricing, ModelRates, PriceRule } from "@/types/models";
import { Section } from "./model-shared";

const zones = ["Asia/Shanghai", "UTC", ...Intl.supportedValuesOf("timeZone")];

function Rates({
  value,
  onChange,
}: {
  value: ModelRates;
  onChange: (rates: ModelRates) => void;
}) {
  return (
    <div className="grid grid-cols-2 gap-4 sm:grid-cols-3">
      {(
        [
          ["input", "输入", "必填"],
          ["output", "输出", "必填"],
          ["cache_read", "缓存读取", "同输入价"],
          ["cache_write", "缓存写入", "同输入价"],
          ["cache_write_1h", "缓存写入（1 小时）", "同缓存写入价"],
        ] as const
      ).map(([key, label, placeholder]) => (
        <Field
          key={key}
          label={label}
          required={key === "input" || key === "output"}
        >
          <Input
            name="pricing"
            inputMode="decimal"
            maxLength={16}
            placeholder={placeholder}
            value={value[key] ?? ""}
            onChange={(e) => onChange({ ...value, [key]: e.target.value })}
          />
        </Field>
      ))}
    </div>
  );
}

export function ModelPricingEditor({
  value,
  onChange,
  error,
}: {
  value: ModelPricing | null;
  onChange: (value: ModelPricing | null) => void;
  error?: string;
}) {
  const [saved, setSaved] = useState<ModelPricing>({
    currency: "CNY",
    timezone: "Asia/Shanghai",
    base: { input: "", output: "" },
    rules: [],
  });
  function update(patch: Partial<ModelPricing>) {
    if (value) onChange({ ...value, ...patch });
  }
  function changeRule(index: number, patch: Partial<PriceRule>) {
    update({
      rules: value?.rules.map((rule, i) =>
        i === index ? { ...rule, ...patch } : rule,
      ),
    });
  }
  function move(from: number, to: number) {
    if (!value) return;
    const rules = [...value.rules];
    [rules[from], rules[to]] = [rules[to], rules[from]];
    update({ rules });
  }
  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between gap-4">
        <div>
          <h2 className="text-sm font-semibold">估算模型费用</h2>
          <p className="mt-1 text-xs leading-5 text-muted">
            保存后仅影响新调用。关闭并保存会清除本模型的规则，保留已记录的费用。
          </p>
        </div>
        <Switch
          aria-label="估算模型费用"
          checked={!!value}
          onCheckedChange={(checked) => {
            if (value) setSaved(value);
            onChange(checked ? saved : null);
          }}
        />
      </div>
      {value && error && (
        <p
          role="alert"
          tabIndex={-1}
          data-field-name="pricing"
          className="text-sm text-danger"
        >
          {error}
        </p>
      )}
      {value && (
        <>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="计价货币">
              <Select
                name="pricing_currency"
                value={value.currency}
                onValueChange={(currency) =>
                  update(
                    currency === "USD"
                      ? { currency }
                      : { currency: "CNY", cny_per_usd: undefined },
                  )
                }
              >
                <option value="CNY">人民币（CNY）</option>
                <option value="USD">美元（USD）</option>
              </Select>
            </Field>
            <Field label="计费时区">
              <SearchableSelect
                name="pricing_timezone"
                value={value.timezone}
                onValueChange={(timezone) => update({ timezone })}
                options={[...new Set([value.timezone, ...zones])]}
                searchLabel="搜索计费时区"
                emptyLabel="没有匹配的时区"
              />
            </Field>
            {value.currency === "USD" && (
              <Field label="每美元折合人民币（元）" required>
                <Input
                  name="pricing"
                  inputMode="decimal"
                  value={value.cny_per_usd ?? ""}
                  onChange={(e) => update({ cny_per_usd: e.target.value })}
                />
              </Field>
            )}
          </div>
          <Section
            title={"基础单价（" + value.currency + " / 百万 Token）"}
            description="输入价适用于未命中缓存的 Token。缓存读写按各自单价估算，不重复计入输入。免费项填 0。"
          >
            <Rates value={value.base} onChange={(base) => update({ base })} />
          </Section>
          <Section
            title="条件单价"
            description="按顺序采用第一条满足全部条件的规则，整次调用按该单价估算。未匹配时使用基础价。时段含开始、不含结束，跨午夜按开始日判断。"
          >
            {value.rules.map((rule, index) => (
              <fieldset
                key={index}
                aria-label={"规则 " + (index + 1)}
                className="min-w-0 space-y-4 rounded-lg border p-4"
              >
                <div className="flex items-center gap-1">
                  <span className="mr-auto text-sm font-medium">
                    规则 {index + 1}
                  </span>
                  <Button
                    size="iconSm"
                    variant="ghost"
                    aria-label="上移"
                    disabled={!index}
                    onClick={() => move(index, index - 1)}
                  >
                    <ArrowUp />
                  </Button>
                  <Button
                    size="iconSm"
                    variant="ghost"
                    aria-label="下移"
                    disabled={index === value.rules.length - 1}
                    onClick={() => move(index, index + 1)}
                  >
                    <ArrowDown />
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() =>
                      update({
                        rules: value.rules.filter((_, i) => i !== index),
                      })
                    }
                  >
                    删除
                  </Button>
                </div>
                <div className="grid grid-cols-2 gap-4">
                  <Field label="适用日期">
                    <Select
                      name={"pricing_days_" + index}
                      value={rule.days}
                      onValueChange={(days) =>
                        changeRule(index, { days: days as PriceRule["days"] })
                      }
                    >
                      <option value="all">每天</option>
                      <option value="weekdays">周一至周五</option>
                      <option value="weekends">周六、周日</option>
                    </Select>
                  </Field>
                  <Field label="单次输入超过（Token）">
                    <Input
                      name="pricing"
                      inputMode="numeric"
                      value={rule.above_input_tokens || ""}
                      placeholder="不限"
                      onChange={(e) => {
                        if (/^\d{0,7}$/.test(e.target.value))
                          changeRule(index, {
                            above_input_tokens: Number(e.target.value),
                          });
                      }}
                    />
                  </Field>
                  {(["start", "end"] as const).map((key) => (
                    <Field
                      key={key}
                      label={key === "start" ? "开始时间" : "结束时间"}
                      hint={key === "start" ? "起止均留空表示全天" : undefined}
                    >
                      <Input
                        name="pricing"
                        type="time"
                        value={rule[key]}
                        onChange={(e) =>
                          changeRule(index, { [key]: e.target.value })
                        }
                      />
                    </Field>
                  ))}
                </div>
                <Rates
                  value={rule.rates}
                  onChange={(rates) => changeRule(index, { rates })}
                />
              </fieldset>
            ))}
            <Button
              variant="outline"
              size="sm"
              disabled={value.rules.length >= 16}
              onClick={() =>
                update({
                  rules: [
                    ...value.rules,
                    {
                      days: "all",
                      start: "",
                      end: "",
                      above_input_tokens: 0,
                      rates: { ...value.base },
                    },
                  ],
                })
              }
            >
              <Plus />
              添加条件规则
            </Button>
          </Section>
        </>
      )}
    </div>
  );
}
