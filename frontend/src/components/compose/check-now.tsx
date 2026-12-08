"use client";

import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Loader2, RotateCcw } from "lucide-react";
import { ApiError } from "@/lib/api/client";
import { deployPolicyService } from "@/lib/api/deploypolicy.service";
import { deployPolicyQuery, deployPolicyQueryKey } from "@/app/projects/[id]/services/[serviceId]/_components/deploy-policy-card";

/**
 * Check now for a compose stack from a repository, where a list names it
 * (Needs you, Instance → Deploy policy): reads its compose file at the
 * branch's head. Once started it follows the service's policy until the
 * check ends, then refreshes the lists; a failed check says why.
 */
export function CheckNowButton({ serviceId, name, className }: { serviceId: string; name: string; className: string }) {
  const queryClient = useQueryClient();
  const [startedAt, setStartedAt] = useState<number | null>(null);
  const policy = useQuery({
    ...deployPolicyQuery(serviceId),
    enabled: startedAt !== null,
    meta: { quietFailure: "the button says the check couldn't be followed" },
  });
  const state = policy.data?.compose_check?.state;
  const error = policy.data?.compose_check?.error;
  const lost = policy.isError;
  const ended = startedAt !== null && (lost || (policy.dataUpdatedAt > startedAt && state !== "checking"));
  useEffect(() => {
    if (!ended) return;
    queryClient.invalidateQueries({ queryKey: ["inbox"] });
    queryClient.invalidateQueries({ queryKey: ["deploy-policy-report"] });
    if (lost) toast.error(`Couldn’t follow the check of ${name}. Reload to see how it ended.`);
    else if (state === "failed") toast.error(`Couldn’t check ${name}: ${error}`);
    else if (state === "refused") toast.error(`${name}’s compose file is refused: ${error}`);
  }, [ended, lost, state, error, name, queryClient]);
  const start = (at: number) => {
    setStartedAt(at);
    queryClient.invalidateQueries({ queryKey: deployPolicyQueryKey(serviceId) });
  };
  const check = useMutation({
    mutationFn: () => deployPolicyService.checkCompose(serviceId),
    onSuccess: () => start(Date.now()),
    onError: (err: Error) => {
      // check_running: one is on its way already; follow it.
      if (err instanceof ApiError && (err.body as { data?: { code?: string } } | null)?.data?.code === "check_running") {
        start(Date.now());
        return;
      }
      toast.error(err.message || `Couldn’t check ${name}`);
    },
  });
  const checking = check.isPending || (startedAt !== null && !ended);
  return (
    <button
      type="button"
      className={className}
      disabled={checking}
      onClick={() => check.mutate()}
      aria-label={checking ? `Checking: ${name}` : `Check now: ${name}`}
    >
      {checking ? (
        <Loader2 className="h-3.5 w-3.5 motion-safe:animate-spin" aria-hidden="true" />
      ) : (
        <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
      )}
      {checking ? "Checking…" : "Check now"}
    </button>
  );
}
