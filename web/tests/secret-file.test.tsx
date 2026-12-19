import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { expect, it, vi } from "vitest";
import { CredentialCatalog } from "@/features/credentials/catalog";
import { request } from "@/api/client";

vi.mock("@/app/auth", () => ({ useAuth: () => ({ settings: {} }) }));
vi.mock("@/api/client", async (original) => ({
  ...(await original<typeof import("@/api/client")>()),
  request: vi.fn(),
}));

it("uploads binary credentials and rotates with pasted UTF-8 text without reading back content", async () => {
  const base = "/me/credentials";
  const mock = vi.mocked(request);
  let saved = false;
  mock.mockImplementation(async (_, opts = {}) => {
    if (opts.method === "POST") saved = true;
    const items = saved
      ? [
          {
            id: "3",
            name: "cluster",
            code: "cluster",
            kind: "secret_file",
            file_name: "key.bin",
            file_size: 3,
            identifier: "",
            enabled: true,
            version: "v1",
          },
        ]
      : [];
    return { data: { items }, etag: "", status: 200 };
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <CredentialCatalog personal />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  const user = userEvent.setup();
  const create = screen.getByRole("button", { name: "新建凭据" });
  await waitFor(() => expect(create).toBeEnabled());
  await user.click(create);
  await user.type(screen.getByRole("textbox", { name: "名称" }), "cluster");
  async function select(name: string, option: string) {
    await user.click(screen.getByRole("combobox", { name }));
    await user.click(await screen.findByRole("option", { name: option }));
  }
  await select("凭据类型", "文件凭据");
  const input = screen.getByLabelText(/凭据文件/);
  const save = screen.getByRole("button", { name: "保存凭据" });
  expect(save).toBeDisabled();
  await user.upload(input, new File([new Uint8Array(65537)], "large"));
  expect(await screen.findByText("文件大小不能超过 64 KiB")).toBeVisible();
  expect(save).toBeDisabled();
  await user.upload(input, new File([new Uint8Array([0, 255, 10])], "key.bin"));
  expect(save).toBeEnabled();
  await user.click(save);
  await screen.findByText("key.bin");
  expect(mock).toHaveBeenCalledWith(
    base,
    expect.objectContaining({
      method: "POST",
      body: expect.objectContaining({
        kind: "secret_file",
        material: { file_name: "key.bin", file: "AP8K" },
      }),
    }),
  );
  await user.click(screen.getByRole("button", { name: "轮换" }));
  await select("内容来源", "粘贴文本");
  const content = screen.getByRole("textbox", { name: "文件内容" });
  expect(content).toHaveValue("");
  const text = "配置\nline two\n";
  await user.click(content);
  await user.paste(text);
  await user.click(screen.getByRole("button", { name: "保存新材料" }));
  await waitFor(() =>
    expect(mock).toHaveBeenCalledWith(
      base + "/3",
      expect.objectContaining({
        method: "PATCH",
        etag: '"v1"',
        body: {
          material: {
            file_name: "key.bin",
            file: Buffer.from(text).toString("base64"),
          },
        },
      }),
    ),
  );
});
