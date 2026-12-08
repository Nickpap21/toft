import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { CheckNowButton } from "./check-now";

const svc = vi.hoisted(() => ({ checkCompose: vi.fn(), getForService: vi.fn() }));
vi.mock("@/lib/api/deploypolicy.service", () => ({ deployPolicyService: svc }));
const toastError = vi.hoisted(() => vi.fn());
vi.mock("sonner", () => ({ toast: { error: toastError } }));

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = vi.spyOn(client, "invalidateQueries");
  render(
    <QueryClientProvider client={client}>
      <CheckNowButton serviceId="s1" name="billing-api / ledger" className="" />
    </QueryClientProvider>,
  );
  return invalidate;
}

// The list naming the stack (Needs you, the report) doesn't carry the run:
// the button follows the service's policy until the check ends.
describe("CheckNowButton", () => {
  it("stays Checking… while the check runs, then refreshes the lists", async () => {
    svc.checkCompose.mockResolvedValue(undefined);
    svc.getForService.mockResolvedValueOnce({ compose_check: { state: "checking", error: "" } });
    svc.getForService.mockResolvedValue({ compose_check: null });
    const invalidate = setup();
    fireEvent.click(screen.getByRole("button", { name: "Check now: billing-api / ledger" }));
    expect(await screen.findByRole("button", { name: "Checking: billing-api / ledger" })).toBeTruthy();
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ["inbox"] }), { timeout: 4000 });
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["deploy-policy-report"] });
    expect(screen.getByRole("button", { name: "Check now: billing-api / ledger" })).toBeTruthy();
    expect(toastError).not.toHaveBeenCalled();
  });

  it("says why when the check fails", async () => {
    svc.checkCompose.mockResolvedValue(undefined);
    svc.getForService.mockResolvedValue({ compose_check: { state: "failed", error: "the repository couldn’t be fetched" } });
    setup();
    fireEvent.click(screen.getByRole("button", { name: "Check now: billing-api / ledger" }));
    await waitFor(() =>
      expect(toastError).toHaveBeenCalledWith("Couldn’t check billing-api / ledger: the repository couldn’t be fetched"),
    );
    expect(screen.getByRole("button", { name: "Check now: billing-api / ledger" })).toBeTruthy();
  });
});
