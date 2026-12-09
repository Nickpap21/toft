import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import type { Domain, TemporaryAddress } from "@/lib/api/domain.service";
import type { Service } from "@/lib/api/service.service";
import { Domains } from "./domains";

// A temporary address for a service that exists (board TemporaryAddress,
// plan 2026-12-09): the dialog asks for protection where the API does, sends
// only which one, shows a login once and deploys after it, and a service
// that gets none says why.

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
const HOST = "loki-production-shop.203-0-113-10.sslip.io";
let info: TemporaryAddress;
let list: Partial<Domain>[] = [];
let bodies: unknown[] = [];
vi.mock("@/lib/api/client", async (importOriginal) => {
  const orig = await importOriginal<typeof import("@/lib/api/client")>();
  return {
    ...orig,
    fetchAPI: async (path: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        const body = JSON.parse(String(init.body));
        bodies.push(body);
        return { id: "d1", hostname: HOST, temporary: true, ...(body.protection === "login" && { login: { user: "toft", password: "q7Vd2mXwP9sLk4RtZ8nHb3Yc" } }) };
      }
      if (path.endsWith("/domains/temporary")) return info;
      if (path.endsWith("/domains/check")) return { server: { address: "203.0.113.10" }, domains: [], routing_known: false, routed_removed: [] };
      return list;
    },
  };
});

const client = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });
function open(service: Partial<Service>, onDeploy = vi.fn(), canDeploy = true, queries = client()) {
  render(
    <QueryClientProvider client={queries}>
      <Domains
        service={{ id: "s1", name: "loki", port: 3100, source_type: "docker-image", runtime_status: "running", kind: "app", ...service } as Service}
        serviceId="s1"
        canDeploy={canDeploy}
        deployLabel="Deploy"
        deployBusy={false}
        onDeploy={onDeploy}
        adding={false}
        onAdding={vi.fn()}
        addingTemporary
        onAddingTemporary={vi.fn()}
      >
        {null}
      </Domains>
    </QueryClientProvider>,
  );
  return onDeploy;
}

beforeEach(() => {
  info = { hostname: HOST, reason: "", protection: "", caller_address: "198.51.100.24" };
  list = [];
  bodies = [];
});

it("a service with no login of its own needs protection: a login by default, shown once, and the deploy waits for Done", async () => {
  info.protection = "required";
  const queries = client();
  const onDeploy = open({}, vi.fn(), true, queries);
  expect(await screen.findByText("loki has no login of its own")).toBeTruthy();
  expect(screen.getByText("Required")).toBeTruthy();
  expect(screen.getAllByRole("radio").map((r) => (r as HTMLInputElement).checked)).toEqual([true, false]);
  expect(screen.queryByText("Add without protection")).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "Add and deploy loki" }));
  expect(await screen.findByText("The login for loki’s address")).toBeTruthy();
  expect(bodies).toEqual([{ temporary: true, protection: "login" }]);
  expect(screen.getByText("q7Vd2mXwP9sLk4RtZ8nHb3Yc")).toBeTruthy();
  expect(onDeploy).not.toHaveBeenCalled();

  // Shown once: neither a refetch that now finds the address nor Escape takes it away.
  info = { ...info, reason: "temporary_exists", protection: "" };
  await queries.refetchQueries({ queryKey: ["temporary-address", "s1"] });
  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
  expect(screen.getByText("q7Vd2mXwP9sLk4RtZ8nHb3Yc")).toBeTruthy();
  expect(onDeploy).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Done" }));
  expect(onDeploy).toHaveBeenCalledTimes(1);
});

it("an admin tool is offered the three, and Only from my address sends no address", async () => {
  info.protection = "offered";
  open({ name: "grafana", kind: "tool" });
  expect(await screen.findByText("grafana is an admin tool")).toBeTruthy();
  expect(screen.getAllByRole("radio")).toHaveLength(3);
  fireEvent.click(screen.getByRole("radio", { name: /Only from my address \(198\.51\.100\.24\)/ }));
  fireEvent.click(screen.getByRole("button", { name: "Add only" }));
  await waitFor(() => expect(bodies).toEqual([{ temporary: true, protection: "caller_address" }]));
});

it("Only from my address is off, with why, when Toft sees no public IPv4 address", async () => {
  info = { ...info, protection: "required", caller_address: "" };
  open({});
  const only = (await screen.findByRole("radio", { name: /Only from my address/ })) as HTMLInputElement;
  expect(only.disabled).toBe(true);
  expect(screen.getByText(/doesn’t see you at a public IPv4 address/)).toBeTruthy();
});

it("an app is added as it is, with the first-look line", async () => {
  open({ name: "docs" });
  expect(await screen.findByText("Public, for a first look. Use a real domain for anything with logins.")).toBeTruthy();
  expect(screen.queryByRole("radiogroup")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Add only" }));
  await waitFor(() => expect(bodies).toEqual([{ temporary: true }]));
});

it("a port that doesn’t speak HTTP says why, and opens no dialog", async () => {
  info = { hostname: "", reason: "no_http_port", protection: "", caller_address: "198.51.100.24" };
  open({ name: "db", port: 5432 });
  expect(await screen.findByText("No temporary address for db.")).toBeTruthy();
  expect(screen.getByText(/Its port \(5432\) doesn’t speak HTTP/)).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("its row says what stands in front of it", async () => {
  info.reason = "temporary_exists";
  list = [{ id: "d1", hostname: HOST, temporary: true, created_at: "2026-12-09T10:00:00Z", created_by: "ana", redirect_to: null, certificate_at: null }];
  open({ name: "grafana", kind: "tool" });
  expect(await screen.findByText("Anyone can reach this.")).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
});

it("its row behind a login or an allowlist says which", async () => {
  info.reason = "temporary_exists";
  list = [{ id: "d1", hostname: HOST, temporary: true, created_at: "2026-12-09T10:00:00Z", created_by: "ana", redirect_to: null, certificate_at: null }];
  open({ basic_auth_user: "toft" });
  expect(await screen.findByText(/Behind a login \(user/)).toBeTruthy();
});
