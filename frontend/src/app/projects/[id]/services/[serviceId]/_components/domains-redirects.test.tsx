import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Service } from "@/lib/api/service.service";
import { Domains } from "./domains";

// Settings › Domains' redirects (board DomainRedirects, views service, target,
// states, redirect, redirecterr, serve, refused): what a row says, its menu,
// and the three dialogs. A viewer sees the rows and no actions.

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const at = { created_at: "2026-10-02T00:00:00Z", created_by: "sam", routed_at: "2026-10-02T00:00:00Z", temporary: false, redirect_permanent: false };
const apex = { ...at, id: "apex", hostname: "storefront.example", redirect_to: null as string | null };
const www = { ...at, id: "www", hostname: "www.storefront.example", redirect_to: "apex", redirect_permanent: true };
const old = { ...at, id: "old", hostname: "old.storefront.example", redirect_to: "apex" };
const shop = { ...at, id: "shop", hostname: "shop.storefront.example", redirect_to: null };
const fact = (d: { id: string; hostname: string }, extra: object = {}) => ({ id: d.id, hostname: d.hostname, dns: "here", addresses: ["203.0.113.10"], certificate: "valid", not_after: "2026-12-19T00:00:00Z", routed: true, routed_redirect_to: null, ...extra });

let list: (typeof apex)[] = [];
let facts: object[] = [];
let calls: { method: string; path: string; body?: unknown }[] = [];
let refuse: { status: number; code: string; message: string } | null = null;
let held: Promise<void> | null = null;
vi.mock("@/lib/api/client", async (importOriginal) => {
  const orig = await importOriginal<typeof import("@/lib/api/client")>();
  return {
    ...orig,
    fetchAPI: async (path: string, init?: RequestInit) => {
      if (init?.method && init.method !== "GET") {
        calls.push({ method: init.method, path, body: init.body ? JSON.parse(String(init.body)) : undefined });
        await held;
        if (refuse) throw new orig.ApiError(refuse.message, refuse.status, { error: refuse.message, data: { code: refuse.code } });
        return {};
      }
      if (path.endsWith("/domains/check")) return { server: { name: "fsn1-prod-01", address: "203.0.113.10" }, checked_at: "2026-12-05T14:02:00Z", domains: facts, routing_known: true, routed_removed: [] };
      return list;
    },
  };
});

const service = { id: "s1", name: "web", port: 3000, source_type: "git", runtime_status: "running" } as unknown as Service;
const server = { id: "srv", name: "fsn1-prod-01" } as never;

function show(canDeploy = true, onDeploy = vi.fn()) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Domains service={service} serviceId="s1" server={server} canDeploy={canDeploy} deployLabel="Deploy main" deployBusy={false} onDeploy={onDeploy} deployConfirms adding={false} onAdding={vi.fn()}>
        {null}
      </Domains>
    </QueryClientProvider>,
  );
  return onDeploy;
}
// A target's name is also in the rows that redirect to it: its own row comes first.
const row = async (host: string) => (await screen.findAllByText(host, { selector: "td span" }))[0].closest("tr")!;
async function menu(host: string) {
  fireEvent.keyDown(await screen.findByRole("button", { name: `More for ${host}` }), { key: "Enter" });
  return screen.findByRole("menu");
}

beforeEach(() => {
  list = [apex, www, old, shop];
  facts = [fact(apex), fact(www, { routed_redirect_to: "storefront.example", redirect: "ok", redirect_status: 308 }), fact(old, { routed_redirect_to: "storefront.example", redirect: "wrong", redirect_status: 200 }), fact(shop)];
  calls = [];
  refuse = null;
  held = null;
});

describe("a row of a name that redirects", () => {
  it("says where to and which kind, and its target how many redirect to it", async () => {
    show();
    expect((await row("www.storefront.example")).textContent).toContain("Redirects tostorefront.example· permanent");
    expect((await row("old.storefront.example")).textContent).toContain("· temporary");
    expect((await row("storefront.example")).textContent).toContain("2 names redirect here");
  });

  it("marks the redirect the server answers, and says what answered instead", async () => {
    show();
    expect(within(await row("www.storefront.example")).getByText("Redirects")).toBeTruthy();
    await waitFor(async () =>
      expect((await row("old.storefront.example")).textContent).toContain(
        "Answers 200 instead of redirecting: something in front of fsn1-prod-01, such as a Cloudflare page rule, serves it.",
      ),
    );
  });

  it("says a redirect to somewhere else without calling its status wrong", async () => {
    facts = [fact(apex), fact(www, { routed_redirect_to: "storefront.example", redirect: "wrong", redirect_status: 301 })];
    list = [apex, www];
    show();
    await waitFor(async () => expect((await row("www.storefront.example")).textContent).toContain("Redirects, but not to storefront.example"));
  });

  it("waits for the next deploy while the live route still serves it, and the banner says what changes", async () => {
    list = [apex, { ...www, redirect_to: null }, { ...shop, redirect_to: "apex" }];
    facts = [fact(apex), fact(www, { routed_redirect_to: "storefront.example" }), fact(shop)];
    show();
    expect(within(await row("shop.storefront.example")).getByText("Waits for the next deploy")).toBeTruthy();
    const banner = await screen.findByRole("status");
    expect(banner.textContent).toContain("2 changes wait for the next deploy:");
    expect(banner.textContent).toContain("shop.storefront.example redirects to storefront.example and www.storefront.example serves web again.");
    expect(banner.textContent).toContain("Until web deploys, Traefik routes both as before.");
    // Opening www now would still redirect there: no Open link until the deploy.
    expect(screen.queryByRole("link", { name: "Open www.storefront.example in a new tab" })).toBeNull();
    expect(screen.getByRole("link", { name: "Open storefront.example in a new tab" })).toBeTruthy();
    // Opening www now would still redirect there: no Open link until the deploy.
    expect(screen.queryByRole("link", { name: "Open www.storefront.example in a new tab" })).toBeNull();
    expect(screen.getByRole("link", { name: "Open storefront.example in a new tab" })).toBeTruthy();
  });
});

describe("a viewer", () => {
  it("sees the rows and no menu, and nothing to deploy", async () => {
    list = [apex, { ...shop, redirect_to: "apex" }];
    facts = [fact(apex), fact(shop)];
    show(false);
    await row("shop.storefront.example");
    expect(screen.getByRole("link", { name: "Open storefront.example in a new tab" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^More for/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Deploy/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Remove/ })).toBeNull();
  });
});

describe("the row menu", () => {
  it("turns Redirect to… off, with why, on a name others redirect to", async () => {
    show();
    const item = within(await menu("storefront.example")).getByRole("menuitem", { name: /^Redirect to…/ });
    expect(item.getAttribute("aria-disabled")).toBe("true");
    expect(item.textContent).toContain("2 names redirect here, and a redirect can't lead to another redirect.");
    expect(within(screen.getByRole("menu")).queryByRole("menuitem", { name: "Serve the app" })).toBeNull();
  });

  it("says why on a wildcard, a temporary name and an only name", async () => {
    list = [{ ...apex, id: "w", hostname: "*.storefront.example" }, { ...apex, id: "t", hostname: "web.203-0-113-10.sslip.io", temporary: true }, shop];
    facts = [];
    show();
    expect((await menu("*.storefront.example")).textContent).toContain("A wildcard can't redirect.");
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
    expect((await menu("web.203-0-113-10.sslip.io")).textContent).toContain("A temporary name can't redirect.");
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
    expect((await menu("shop.storefront.example")).textContent).toContain("web has no other name to redirect to.");
  });
});

describe("Redirect to…", () => {
  async function open() {
    const onDeploy = show();
    fireEvent.click(within(await menu("shop.storefront.example")).getByRole("menuitem", { name: "Redirect to…" }));
    await screen.findByRole("dialog", { name: "Redirect shop.storefront.example" });
    return onDeploy;
  }

  it("offers only the names that serve the app, and saves the target and the kind", async () => {
    const onDeploy = await open();
    expect(within(screen.getByRole("combobox", { name: "To" })).getAllByRole("option").map((o) => o.textContent)).toEqual(["storefront.example"]);
    fireEvent.click(screen.getByRole("button", { name: "Temporary" }));
    fireEvent.click(screen.getByRole("button", { name: "Save only" }));
    await waitFor(() => expect(calls).toEqual([{ method: "PATCH", path: "/api/v1/services/s1/domains/shop", body: { redirect_to: "apex", redirect_permanent: false } }]));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(onDeploy).not.toHaveBeenCalled();
  });

  it("Save and deploy deploys through the page's deploy, once it is saved", async () => {
    const onDeploy = await open();
    fireEvent.click(screen.getByRole("button", { name: "Save and deploy web…" }));
    await waitFor(() => expect(onDeploy).toHaveBeenCalledTimes(1));
    expect(calls).toHaveLength(1);
  });

  it("reads Saving… with every button off while it saves", async () => {
    let release = () => {};
    held = new Promise((r) => (release = r));
    await open();
    fireEvent.click(screen.getByRole("button", { name: "Save only" }));
    expect(((await screen.findByRole("button", { name: "Saving…" })) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Save only" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(true);
    release();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("stays open on a refusal, says the target redirects now, and deploys nothing", async () => {
    const onDeploy = await open();
    refuse = { status: 409, code: "redirect_chain", message: "the target redirects" };
    // Someone redirected the target meanwhile: the list read again says where.
    list = [{ ...apex, redirect_to: "old" }, www, { ...old, redirect_to: null }, shop];
    fireEvent.click(screen.getByRole("button", { name: "Save and deploy web…" }));
    const alert = await screen.findByRole("alert");
    await waitFor(() => expect(alert.textContent).toContain("Not saved: storefront.example redirects now"));
    expect(alert.textContent).toContain("It goes to old.storefront.example, and a redirect can’t lead to another redirect. Pick a name that serves web.");
    expect(onDeploy).not.toHaveBeenCalled();
    expect(within(screen.getByRole("combobox", { name: "To" })).getAllByRole("option").map((o) => o.textContent)).toEqual(["old.storefront.example"]);
  });
});

describe("Serve the app", () => {
  it("warns that a permanent redirect is remembered, and saves no target", async () => {
    show();
    fireEvent.click(within(await menu("www.storefront.example")).getByRole("menuitem", { name: "Serve the app" }));
    const dialog = await screen.findByRole("dialog", { name: "Serve the app on www.storefront.example" });
    expect(dialog.textContent).toContain("Its redirect was permanent, so browsers that visited it may keep going to storefront.example");
    fireEvent.click(screen.getByRole("button", { name: "Save only" }));
    await waitFor(() => expect(calls).toEqual([{ method: "PATCH", path: "/api/v1/services/s1/domains/www", body: { redirect_to: null } }]));
  });

  it("says nothing about browsers for a temporary one", async () => {
    show();
    fireEvent.click(within(await menu("old.storefront.example")).getByRole("menuitem", { name: "Serve the app" }));
    expect((await screen.findByRole("dialog")).textContent).not.toContain("browsers");
  });
});

describe("Remove… on a name others redirect to", () => {
  it("removes nothing, lists the names, and makes one serve the app from there", async () => {
    show();
    fireEvent.click(within(await menu("storefront.example")).getByRole("menuitem", { name: "Remove…" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Can’t remove storefront.example" });
    expect(dialog.textContent).toContain("Two of web’s names redirect to it, and would send their visitors nowhere. Nothing was changed.");
    expect(within(dialog).getByRole("button", { name: "Remove old.storefront.example" })).toBeTruthy();
    expect(calls).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Serve the app on www.storefront.example" }));
    await waitFor(() => expect(calls).toEqual([{ method: "PATCH", path: "/api/v1/services/s1/domains/www", body: { redirect_to: null } }]));
  });

  it("reads Removing… with every button off while it removes one of them", async () => {
    let release = () => {};
    held = new Promise((r) => (release = r));
    show();
    fireEvent.click(within(await menu("storefront.example")).getByRole("menuitem", { name: "Remove…" }));
    const dialog = await screen.findByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove old.storefront.example" }));
    const busy = await within(dialog).findByRole("button", { name: "Removing… old.storefront.example" });
    expect(busy.textContent).toBe("Removing…");
    expect(within(dialog).getAllByRole("button").every((b) => (b as HTMLButtonElement).disabled)).toBe(true);
    expect(within(dialog).getByRole("button", { name: "Serve the app on old.storefront.example" }).textContent).toBe("Serve the app");
    expect(calls).toEqual([{ method: "DELETE", path: "/api/v1/services/s1/domains/old", body: undefined }]);
    release();
    await waitFor(() => expect((within(dialog).getByRole("button", { name: "Close" }) as HTMLButtonElement).disabled).toBe(false));
  });

  it("asks to confirm as before once nothing redirects to it", async () => {
    list = [apex, shop];
    facts = [fact(apex), fact(shop)];
    show();
    fireEvent.click(within(await menu("storefront.example")).getByRole("menuitem", { name: "Remove…" }));
    expect(await screen.findByRole("dialog", { name: "Remove storefront.example from web?" })).toBeTruthy();
  });
});
