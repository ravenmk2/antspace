import { expect, it } from "vitest";
import {
  bindingParameters,
  generationDraft,
  generationParameters,
} from "@/features/agents/resources/generation-parameters";

it("preserves zero sampling values and multi-line stop sequences on a binding", () => {
  const values = {
    response_format: {
      type: "json_schema",
      schema: { type: "object", required: ["answer"] },
    },
    temperature: 0,
    top_p: 0,
    max_output_tokens: 2048,
    stop: ["\n\n", "结束"],
  };
  expect(generationParameters(generationDraft(values), 2048)).toEqual(values);
  expect(generationParameters(generationDraft({}), 2048)).toEqual({});
});

it("checks the model output limit and the UTF-8 length of stop sequences", () => {
  expect(() =>
    generationParameters(generationDraft({ max_output_tokens: 2049 }), 2048),
  ).toThrow();
  expect(() =>
    generationParameters(generationDraft({ stop: ["停".repeat(43)] })),
  ).toThrow();
});

it("validates the effective output and sends a cleared window as null", () => {
  const model = { context_window: 1048576, max_output_tokens: 256000 };
  const draft = generationDraft({}, 131072);
  expect(() => bindingParameters(draft, model)).toThrow(/单次最大输出必须小于/);
  draft.max_output_tokens = "8192";
  expect(bindingParameters(draft, model)).toEqual({
    context_window_limit: 131072,
    generation_parameters: { max_output_tokens: 8192 },
  });
  for (const raw of ["0", "131072.1", "1048577", "abc"]) {
    expect(() =>
      bindingParameters({ ...draft, windowLimit: raw }, model),
    ).toThrow(/助手上下文窗口/);
  }
  expect(
    bindingParameters({ ...draft, windowLimit: "" }, model)
      .context_window_limit,
  ).toBeNull();
});
