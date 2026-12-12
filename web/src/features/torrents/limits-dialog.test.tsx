import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { torrent } from "@/test/fixtures";
import { LimitsDialog } from "./limits-dialog";

afterEach(() => {
  vi.unstubAllGlobals();
});

function setup(torrents = [torrent()]) {
  const bodies: unknown[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (req: Request) => {
      bodies.push(await req.json());
      return new Response(null, { status: 204 });
    }),
  );
  const onOpenChange = vi.fn<(open: boolean) => void>();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <LimitsDialog torrents={torrents} open onOpenChange={onOpenChange} />
    </QueryClientProvider>,
  );
  return { bodies, onOpenChange };
}

test("sets only the limit that changed, on every torrent", async () => {
  const { bodies, onOpenChange } = setup([
    torrent({ hash: "a".repeat(40), downloadLimit: 1024, uploadLimit: 4096 }),
    torrent({ hash: "b".repeat(40), downloadLimit: 2048, uploadLimit: 4096 }),
  ]);
  const user = userEvent.setup();
  expect(screen.getByText("The torrents have different limits.")).toBeTruthy();
  expect((screen.getByLabelText("Upload limit") as HTMLInputElement).value).toBe("4");
  const save = screen.getByRole("button", { name: "Save" });
  expect(save.hasAttribute("disabled")).toBe(true);
  await user.clear(screen.getByLabelText("Upload limit"));
  await user.click(save);
  await vi.waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  expect(bodies).toEqual([
    { action: "setLimits", hashes: ["a".repeat(40), "b".repeat(40)], uploadLimit: 0 },
  ]);
});

test("sets a download limit in MiB/s", async () => {
  const { bodies, onOpenChange } = setup();
  const user = userEvent.setup();
  await user.type(screen.getByLabelText("Download limit"), "1.5");
  await user.click(screen.getAllByLabelText("Unit")[0]!);
  await user.click(await screen.findByRole("option", { name: "MiB/s" }));
  await user.click(screen.getByRole("button", { name: "Save" }));
  await vi.waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  expect(bodies).toEqual([
    { action: "setLimits", hashes: ["a".repeat(40)], downloadLimit: 1.5 * 1024 * 1024 },
  ]);
});
