import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Service } from "@/lib/api/service.service";
import { Domains } from "./domains";

// Settings › Domains' Add only · Add and deploy (D-145, 7g step 8): Add and
// deploy hands the deploy to the page's, which confirms a protected one. And
// the www pair (board DomainRedirects, views addwww to partial): the other
// half is offered, the target is added first, and a second name that fails
// leaves the first, said so, with nothing deployed.

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
const posts: string[] = [];
let bodies: { hostname: string; redirect_to?: string; redirect_permanent?: boolean }[] = [];
let listFails = false;
let list: unknown[] = [];
/** The POSTs that fail, by their order. */
let refuse: number[] = [];
/** Held: the POST waits for it. */
let held: Promise<void> | null = null;
vi.mock("@/lib/api/client", async (importOriginal) => {
  const orig = await importOriginal<typeof import("@/lib/api/client")>();
  return {
    ...orig,
    fetchAPI: async (path: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        posts.push(path);
        bodies.push(JSON.parse(String(init.body)));
        await held;
        if (refuse.includes(posts.length)) throw new orig.ApiError("this hostname already belongs to a service", 409, { error: "taken" });
        return { id: `dom-${posts.length}`, hostname: bodies[bodies.length - 1].hostname };
      }
      if (path.endsWith("/domains/check")) return { server: { address: "203.0.113.10" }, domains: [], routing_known: false, routed_removed: [] };
      if (listFails) throw new orig.ApiError("boom", 500, { error: "boom" });
      return list;
    },
  };
});

const service = { id: "s1", name: "api", port: 8080, source_type: "git", runtime_status: "running" } as unknown as Service;

function open(onDeploy: () => void, host = "shop.acme.example") {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Domains service={service} serviceId="s1" canDeploy deployLabel="Deploy main" deployBusy={false} onDeploy={onDeploy} deployConfirms adding onAdding={vi.fn()}>
        {null}
      </Domains>
    </QueryClientProvider>,
  );
  fireEvent.change(screen.getByRole("textbox", { name: "Domain" }), { target: { value: host } });
}

beforeEach(() => {
  posts.length = 0;
  bodies = [];
  listFails = false;
  list = [];
  refuse = [];
  held = null;
});

describe("the domains list when its read fails", () => {
  it("says so, with Retry, and no No domains yet", async () => {
    listFails = true;
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <Domains service={service} serviceId="s1" canDeploy deployLabel="Deploy main" deployBusy={false} onDeploy={vi.fn()} deployConfirms adding={false} onAdding={vi.fn()}>
          {null}
        </Domains>
      </QueryClientProvider>,
    );
    expect(await screen.findByText("Couldn’t load the domains of api.")).toBeTruthy();
    expect(screen.getByRole("button", { name: /^Retry/ })).toBeTruthy();
    expect(screen.queryByText("No domains yet.")).toBeNull();
  });
});

describe("Add a domain", () => {
  it("Add and deploy adds it, then deploys through the page's deploy", async () => {
    const onDeploy = vi.fn();
    open(onDeploy);
    fireEvent.click(screen.getByRole("button", { name: "Add and deploy api…" }));
    await waitFor(() => expect(onDeploy).toHaveBeenCalledTimes(1));
    expect(posts).toEqual(["/api/v1/services/s1/domains"]);
  });

  it("Add only adds it and deploys nothing", async () => {
    const onDeploy = vi.fn();
    open(onDeploy);
    fireEvent.click(screen.getByRole("button", { name: "Add only" }));
    await waitFor(() => expect(posts).toEqual(["/api/v1/services/s1/domains"]));
    expect(onDeploy).not.toHaveBeenCalled();
  });
});

describe("Add a domain and its www", () => {
  it("offers the other half unticked for a name of three labels", () => {
    open(vi.fn());
    expect((screen.getByRole("checkbox", { name: "Also add www.shop.acme.example" }) as HTMLInputElement).checked).toBe(false);
    expect(screen.queryByRole("radiogroup")).toBeNull();
  });

  it("offers it ticked for a name of two labels, adds the target first, then deploys once", async () => {
    const onDeploy = vi.fn();
    open(onDeploy, "shop.example");
    expect((screen.getByRole("checkbox", { name: "Also add www.shop.example" }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Add both and deploy api…" }));
    await waitFor(() => expect(onDeploy).toHaveBeenCalledTimes(1));
    expect(bodies).toEqual([
      { hostname: "shop.example", tls_enabled: true },
      { hostname: "www.shop.example", tls_enabled: true, redirect_to: "dom-1", redirect_permanent: true },
    ]);
  });

  it("adds the other half first when the name typed is the one that redirects, with the kind chosen", async () => {
    open(vi.fn(), "www.shop.example");
    fireEvent.click(screen.getByRole("radio", { name: "www.shop.example redirects to shop.example" }));
    fireEvent.click(screen.getByRole("button", { name: "Temporary" }));
    fireEvent.click(screen.getByRole("button", { name: "Add only" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies[0]).toEqual({ hostname: "shop.example", tls_enabled: true });
    expect(bodies[1]).toEqual({ hostname: "www.shop.example", tls_enabled: true, redirect_to: "dom-1", redirect_permanent: false });
  });

  it("Both serve asks for no kind and redirects nothing", async () => {
    open(vi.fn(), "shop.example");
    fireEvent.click(screen.getByRole("radio", { name: /^Both serve api/ }));
    expect(screen.queryByRole("group", { name: "Redirect" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Add only" }));
    await waitFor(() => expect(bodies).toHaveLength(2));
    expect(bodies.some((b) => "redirect_to" in b)).toBe(false);
  });

  it("redirects to the other half in one request when it is the service's already", async () => {
    list = [{ id: "d0", hostname: "shop.example", redirect_to: null, redirect_permanent: false, temporary: false, created_at: "2026-10-02T00:00:00Z", created_by: "sam" }];
    open(vi.fn(), "www.shop.example");
    expect(((await screen.findByRole("checkbox", { name: "Redirect it to shop.example" })) as HTMLInputElement).checked).toBe(true);
    expect(screen.queryByRole("radiogroup")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Add only" }));
    await waitFor(() => expect(bodies).toEqual([{ hostname: "www.shop.example", tls_enabled: true, redirect_to: "d0", redirect_permanent: true }]));
  });

  it("says which of the two was added when the second is refused, deploys nothing, and tries only that one again", async () => {
    const onDeploy = vi.fn();
    refuse = [2];
    open(onDeploy, "shop.example");
    fireEvent.click(screen.getByRole("button", { name: "Add both and deploy api…" }));
    const dialog = await screen.findByRole("alertdialog", { name: "One of the two names was added" });
    expect(dialog.textContent).toContain("api wasn’t deployed.");
    expect(screen.getByRole("alert").textContent).toBe("Not added: this hostname already belongs to a service");
    expect(onDeploy).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(bodies).toHaveLength(3));
    expect(bodies[2]).toEqual({ hostname: "www.shop.example", tls_enabled: true, redirect_to: "dom-1", redirect_permanent: true });
    expect(onDeploy).not.toHaveBeenCalled();
  });

  it("reads Adding… with every button off while it adds", async () => {
    let release = () => {};
    held = new Promise((r) => (release = r));
    open(vi.fn());
    fireEvent.click(screen.getByRole("button", { name: "Add only" }));
    const busy = await screen.findByRole("button", { name: "Adding…" });
    expect((busy as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Add only" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement).disabled).toBe(true);
    release();
    await waitFor(() => expect(posts).toHaveLength(1));
  });
});
