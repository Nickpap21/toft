import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api/client";
import type { ServiceDeployPolicy } from "@/lib/api/deploypolicy.service";
import { DeployPolicyActions, DeployPolicyBody } from "./deploy-policy-card";

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("@/components/reauth", () => ({
  GRANT_EXCEPTION_WHY: "",
  REVOKE_EXCEPTION_WHY: "",
  ALLOW_KEY_WHY: "",
  useReauth: () => async () => true,
}));

const getForService = vi.fn();
const grantException = vi.fn();
const grantKey = vi.fn();
vi.mock("@/lib/api/deploypolicy.service", () => ({
  deployPolicyService: {
    getForService: (...args: unknown[]) => getForService(...args),
    grantException: (...args: unknown[]) => grantException(...args),
    grantKey: (...args: unknown[]) => grantKey(...args),
  },
}));

const exception = {
  allowed_rules: ["privileged"],
  allowed_values: [],
  reason: "the first reason",
  updated_at: "2026-11-01T00:00:00Z",
};
const policy = {
  version: "v1",
  service_id: "svc-1",
  mode: "enforce",
  violations: [],
  allowed: [],
  exception,
  compose_checked_at_deploy: false,
  invalid_env_keys: [],
  rules: ["privileged", "docker_socket", "host_network"].map((rule) => ({ rule, description: rule, grantable: true })),
  can_manage_exceptions: true,
  control_plane_restricted: false,
  compose_services: [],
  last_deploy_check: null,
  values_digest: "digest",
  unreviewed: [],
  not_checked: false,
  compose_check: null,
} as unknown as ServiceDeployPolicy;

function renderBody() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <DeployPolicyActions serviceId="svc-1" name="web" canCheck />
      <DeployPolicyBody serviceId="svc-1" name="web" projectId="" compose={false} />
    </QueryClientProvider>,
  );
}

describe("the exception dialog", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    getForService.mockResolvedValue(policy);
  });

  it("keeps the rules and reason chosen through Read it again, and grants on the fresh read", async () => {
    grantException.mockRejectedValueOnce(new ApiError("changed", 409, { code: "changed_since_read" }));
    renderBody();

    await userEvent.click(await screen.findByRole("button", { name: "Change or revoke the exception…" }));
    await userEvent.click(screen.getByRole("checkbox", { name: /docker_socket/ }));
    const reason = screen.getByLabelText("Reason, written to the audit log");
    await userEvent.clear(reason);
    await userEvent.type(reason, "my reason");
    await userEvent.click(screen.getByRole("button", { name: "Update exception" }));
    expect(await screen.findByRole("alert")).toBeTruthy();

    // Another operator allowed host_network and wrote their own reason.
    getForService.mockResolvedValue({
      ...policy,
      version: "v2",
      exception: {
        ...exception,
        allowed_rules: ["privileged", "host_network"],
        reason: "their reason",
        updated_at: "2026-11-09T00:00:00Z",
      },
    });
    await userEvent.click(screen.getByRole("button", { name: "Read it again" }));
    await vi.waitFor(() =>
      expect((screen.getByRole("checkbox", { name: /host_network/ }) as HTMLInputElement).checked).toBe(true),
    );
    await vi.waitFor(() => expect(screen.queryByRole("alert")).toBeNull());

    expect((screen.getByLabelText("Reason, written to the audit log") as HTMLTextAreaElement).value).toBe("my reason");
    expect((screen.getByRole("checkbox", { name: /docker_socket/ }) as HTMLInputElement).checked).toBe(true);

    grantException.mockResolvedValue({ ...exception });
    await userEvent.click(screen.getByRole("button", { name: "Update exception" }));
    expect(grantException).toHaveBeenLastCalledWith(
      "svc-1",
      expect.arrayContaining(["privileged", "host_network", "docker_socket"]),
      "my reason",
      "digest",
      "v2",
    );
  });
});

describe("compose keys outside the defaults", () => {
  const finding = (field: string, over: object = {}) => ({
    rule: "compose_unreviewed", service: "web", field, key: field.replace("services.web.", "services.*."), value: "x", message: `${field} does a thing`, grant: null, ...over,
  });
  const grant = { id: "g1", key: "services.*.dns", value: "[\"10.8.0.1\"]", reason: "office resolver", granted_by: "u1", granted_by_name: "admin", granted_by_email: "", created_at: "2026-12-06T16:05:00Z", stale: false };
  const withKeys = (over: object) => ({
    ...policy,
    exception: null,
    compose_checked_at_deploy: true,
    unreviewed: [
      finding("services.web.ports[0]", { value: "[\"8080:80\"]" }),
      finding("services.web.build.cache_to", { key: undefined }),
      finding("services.web.dns", { value: grant.value, grant }),
    ],
    ...over,
  });
  function renderCard() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
    client.setQueryData(["project", "p1"], { name: "storefront" });
    return render(
      <QueryClientProvider client={client}>
        <DeployPolicyActions serviceId="svc-1" name="web" canCheck />
        <DeployPolicyBody serviceId="svc-1" name="web" projectId="p1" compose />
      </QueryClientProvider>,
    );
  }

  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("says what each key is, and lets an operator allow only the ones that can be", async () => {
    getForService.mockResolvedValue(withKeys({}));
    renderCard();
    expect(await screen.findByText("Compose keys outside the defaults")).toBeTruthy();
    expect(screen.getByText("Refused from the next release")).toBeTruthy();
    expect(screen.getByText("Can’t be allowed")).toBeTruthy();
    expect(screen.getByText("Allowed for storefront")).toBeTruthy();
    expect(screen.getByText(/by admin on 2026-12-06: “office resolver”/)).toBeTruthy();
    expect(screen.getAllByRole("button", { name: "Allow for storefront…" })).toHaveLength(1);
    expect(screen.getByRole("link", { name: "Project settings" }).getAttribute("href")).toBe("/projects/p1/settings#s-compose");
  });

  it("uses warn mode's words, and tells a member who can allow it", async () => {
    getForService.mockResolvedValue(withKeys({ mode: "warn", can_manage_exceptions: false }));
    renderCard();
    expect(await screen.findByText("Not reviewed: logged, not refused")).toBeTruthy();
    expect(screen.queryByText(/refused from the next release/i)).toBeNull();
    expect(screen.queryByRole("button", { name: "Allow for storefront…" })).toBeNull();
    expect(screen.getByText(/An instance operator can allow it for storefront at this value/)).toBeTruthy();
  });

  it("allows a key at its value, with a reason", async () => {
    getForService.mockResolvedValue(withKeys({}));
    grantKey.mockResolvedValue({});
    renderCard();
    await userEvent.click(await screen.findByRole("button", { name: "Allow for storefront…" }));
    const dialog = screen.getByRole("dialog", { name: "Allow ports for storefront" });
    const submit = screen.getAllByRole("button", { name: "Allow for storefront…" }).find((b) => dialog.contains(b))!;
    expect((submit as HTMLButtonElement).disabled).toBe(true);
    await userEvent.type(screen.getByLabelText("Reason"), "admin UI from the office");
    await userEvent.click(submit);
    expect(grantKey).toHaveBeenCalledWith("p1", {
      service_id: "svc-1",
      field: "services.web.ports[0]",
      value: "[\"8080:80\"]",
      reason: "admin UI from the office",
    });
  });
});
