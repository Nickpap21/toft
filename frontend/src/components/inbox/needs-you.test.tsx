import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { inboxItems } from "@/components/home/home";
import type { NeedsYouItem } from "@/lib/api/inbox.service";
import { HomeNeedsRows, NeedsYouRows } from "./needs-you";

vi.mock("next/navigation", () => ({ useRouter: () => ({ push: vi.fn() }) }));
const auth = vi.hoisted(() => ({ operator: false }));
vi.mock("@/context/AuthContext", () => ({
  useAuth: () => ({ user: { orgId: "o1", orgs: [{ org_id: "o1" }, { org_id: "o2" }] }, switchOrg: vi.fn() }),
  useIsOperator: () => auth.operator,
}));

const item = (x: Partial<NeedsYouItem>) =>
  ({ key: "no_backup:panel", kind: "no_backup", category: "servers", title: "The panel host", detail: "1 database, no backups", at: "2026-11-01T10:00:00Z", project_id: null, project: "", severity: "warning", snoozes: true, ...x }) as NeedsYouItem;

function rows(its: NeedsYouItem[], done: boolean) {
  const client = new QueryClient();
  render(<QueryClientProvider client={client}><NeedsYouRows items={inboxItems(its)} now={Date.now()} done={done} onDone={() => {}} /></QueryClientProvider>);
}

// A condition marked done is only put off (the 7 days are the backend's
// snoozeFor): the button says so, and the Done list says when it's back.
describe("Needs you rows", () => {
  it("offers to snooze a condition, and to mark an event done", () => {
    rows([item({}), item({ key: "deploy:d1", kind: "deploy_failed", title: "web", detail: "Deploy failed", snoozes: false })], false);
    expect(screen.getByRole("button", { name: "Snooze “The panel host” for 7 days" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Mark “web” done" })).toBeTruthy();
  });

  it("says when a snoozed row comes back, in the Done list", () => {
    rows([item({ snoozed_until: "2026-11-15T12:00:00Z" })], true);
    expect(screen.getByText("1 database, no backups · Back on 2026-11-15")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Move “The panel host” back to the inbox" })).toBeTruthy();
  });
});

describe("Home's Needs you rows", () => {
  // WCAG 2.5.3: someone saying what the row shows reaches its link.
  it("names the link with the row's own words, the action among them", () => {
    render(<HomeNeedsRows items={inboxItems([item({})])} now={Date.now()} />);
    expect(screen.getByRole("link", { name: /No backups.*The panel host.*Set up backups/ })).toBeTruthy();
  });
});

describe("Compose keys outside the defaults", () => {
  const stack = (x: object) => ({ service_id: "s1", service: "web", project_id: "p1", project: "storefront", environment: "production", org_id: "o1", org: "Founders", from_repository: false, not_checked: false, keys: [], ...x });
  const compose = item({
    key: "compose_unreviewed", kind: "compose_unreviewed", category: "deploys", title: "3 stacks", detail: "From the next release…", snoozes: true, policy_mode: "enforce",
    stacks: [
      stack({ keys: ["ports", "build.cache_to"] }),
      stack({ service_id: "s2", service: "shop", org_id: "o2", org: "acme", keys: ["ports"] }),
      stack({ service_id: "s3", service: "ledger", from_repository: true, not_checked: true }),
    ],
  });

  it("gives each stack its own action, and Open report to operators only", () => {
    auth.operator = false;
    rows([compose], false);
    expect(screen.getByText("Refused from the next release")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open settings" }).getAttribute("href")).toBe("/projects/p1/services/s1?tab=settings#set-policy");
    expect(screen.getByRole("button", { name: "Switch to acme" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Check now: storefront / ledger" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Open report" })).toBeNull();
  });

  it("links the report for an operator, on Home too, with no link around the stacks", () => {
    auth.operator = true;
    render(<QueryClientProvider client={new QueryClient()}><HomeNeedsRows items={inboxItems([{ ...compose, policy_mode: "warn" }])} now={Date.now()} /></QueryClientProvider>);
    expect(screen.getByText("Not reviewed")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open report" }).getAttribute("href")).toBe("/instance/deploy-policy#compose");
    expect(screen.getByRole("link", { name: "Open settings" }).closest("a")?.parentElement?.closest("a")).toBeNull();
  });
});
