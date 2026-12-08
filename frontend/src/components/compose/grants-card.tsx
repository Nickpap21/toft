"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Info } from "lucide-react";
import { btnSm, card, h2, sum } from "@/app/projects/_lib/ui";
import { composeKeyGrantsQueryKey } from "@/app/projects/[id]/services/[serviceId]/_components/deploy-policy-card";
import { REVOKE_KEY_WHY, useReauth } from "@/components/reauth";
import { Read } from "@/components/shell/unreachable";
import { useIsOperator } from "@/context/AuthContext";
import { deployPolicyService, type ComposeKeyGrant } from "@/lib/api/deploypolicy.service";
import { cn } from "@/lib/utils";

/** The password prompt was dismissed: nothing to report. */
class Cancelled extends Error {}

/** A grant's key as the card shows it: dns, not services.*.dns. */
const shortKey = (key: string) => key.replace(/^services\.\*\./, "");

/** When, as the board shows it: 2026-12-08 10:42, in the viewer's zone. */
const when = (iso: string) => {
  const d = new Date(iso);
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
};

/**
 * The compose keys a project may use at a value an instance operator allowed
 * it (the compose allowlist's grants), on the project's settings. Members
 * read them; operators revoke them, with the password confirmed. Grants are
 * made from a service's deploy policy card.
 */
export function ComposeKeysCard({ projectId, projectName }: { projectId: string; projectName: string }) {
  const queryClient = useQueryClient();
  const reauth = useReauth();
  const isOperator = useIsOperator();
  const read = useQuery({
    queryKey: composeKeyGrantsQueryKey(projectId),
    queryFn: () => deployPolicyService.listKeyGrants(projectId),
  });
  const grants = read.data;
  const revoke = useMutation({
    mutationFn: async (g: ComposeKeyGrant) => {
      if (!(await reauth(REVOKE_KEY_WHY))) throw new Cancelled();
      return deployPolicyService.revokeKeyGrant(projectId, g.id);
    },
    onSuccess: (_, g) => {
      toast.success(`${shortKey(g.key)} is no longer allowed for ${projectName}`);
      queryClient.invalidateQueries({ queryKey: composeKeyGrantsQueryKey(projectId) });
      // Each service's card shows the grant on its rows.
      queryClient.invalidateQueries({ queryKey: ["deploy-policy"] });
    },
    onError: (err: Error) => {
      if (!(err instanceof Cancelled)) toast.error(err.message || "Couldn’t revoke the grant");
    },
  });

  return (
    <section id="s-compose" tabIndex={-1} aria-labelledby="compose-h" className={cn(card, "outline-none")}>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-subtle px-4 py-3">
        <span className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
          <h2 id="compose-h" className={h2}>
            Compose keys allowed
          </h2>
          {grants && (
            <span className="inline-flex h-5 min-w-5 items-center justify-center rounded-full bg-raised px-1.5 font-mono text-[11px] text-fg">
              {grants.length}
            </span>
          )}
        </span>
        <span className={sum}>Granted by instance operators</span>
      </div>
      <p className="px-4 pt-3 text-[13px] leading-[19px] text-fg/70">
        Keys Toft doesn’t accept from every project, allowed for {projectName}{" "}
        at one value. Every service of {projectName}, previews included, may use
        the key at that value. A service that changes the value needs a new
        grant.
      </p>
      <Read
        query={read}
        what="the compose keys allowed"
        isEmpty={() => (grants ?? []).length === 0}
        empty={
          <p className="px-4 pb-3.5 pt-2 text-[13px] leading-[19px] text-fg/85">
            No keys are allowed for {projectName}. An instance operator allows
            one from the deploy policy card of the service that uses it.
          </p>
        }
      >
        {() => (
          <table aria-label={`Compose keys allowed for ${projectName}`} className="mt-2 w-full border-collapse text-[13px] max-sm:block">
            <thead className="max-sm:hidden">
              <tr>
                {["Key", "Value", "Reason", "Allowed"].map((h) => (
                  <th key={h} scope="col" className="border-b border-subtle px-4 py-2 text-left text-xs font-medium text-muted">
                    {h}
                  </th>
                ))}
                {isOperator && (
                  <th scope="col" className="border-b border-subtle px-4 py-2">
                    <span className="sr-only">Revoke</span>
                  </th>
                )}
              </tr>
            </thead>
            <tbody className="max-sm:block">
              {(grants ?? []).map((g) => (
                <tr
                  key={g.id}
                  className="align-top max-sm:flex max-sm:flex-col max-sm:gap-1.5 max-sm:border-t max-sm:border-subtle max-sm:px-4 max-sm:py-3.5 max-sm:first:border-t-0"
                >
                  <td className="border-t border-subtle px-4 py-3 [tr:first-child>&]:border-t-0 max-sm:flex max-sm:items-start max-sm:justify-between max-sm:gap-3 max-sm:border-0 max-sm:p-0">
                    <code className="rounded border border-subtle bg-raised px-1.5 py-0.5 font-mono text-xs text-fg">
                      {shortKey(g.key)}
                    </code>
                    {isOperator && (
                      <RevokeButton g={g} revoke={revoke} className="sm:hidden" />
                    )}
                  </td>
                  <td className="border-t border-subtle px-4 py-3 [tr:first-child>&]:border-t-0 max-sm:border-0 max-sm:p-0">
                    <code className="block w-fit max-w-full whitespace-pre-wrap break-all rounded border border-subtle bg-ground px-2 py-1 font-mono text-xs text-fg">
                      {g.value}
                    </code>
                    {g.stale && (
                      <p className="mt-2 flex items-start gap-1.5 text-xs leading-[18px] text-muted">
                        <Info className="mt-0.5 h-3 w-3 flex-none" aria-hidden="true" />
                        No effect: this key is no longer one an operator allows.
                      </p>
                    )}
                  </td>
                  <td className="border-t border-subtle px-4 py-3 leading-5 text-fg [overflow-wrap:anywhere] [tr:first-child>&]:border-t-0 max-sm:border-0 max-sm:p-0">
                    {g.reason}
                  </td>
                  <td className="border-t border-subtle px-4 py-3 [tr:first-child>&]:border-t-0 max-sm:border-0 max-sm:p-0">
                    <span className="flex flex-col">
                      <span className="text-fg [overflow-wrap:anywhere]">{g.granted_by_name || g.granted_by_email || "A deleted account"}</span>
                      <span className="whitespace-nowrap font-mono text-xs text-muted">{when(g.created_at)}</span>
                    </span>
                  </td>
                  {isOperator && (
                    <td className="border-t border-subtle px-4 py-3 text-right [tr:first-child>&]:border-t-0 max-sm:hidden">
                      <RevokeButton g={g} revoke={revoke} />
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Read>
    </section>
  );
}

function RevokeButton({
  g,
  revoke,
  className,
}: {
  g: ComposeKeyGrant;
  revoke: { mutate: (g: ComposeKeyGrant) => void; isPending: boolean; variables?: ComposeKeyGrant };
  className?: string;
}) {
  const busy = revoke.isPending && revoke.variables?.id === g.id;
  return (
    <button
      type="button"
      className={cn(btnSm, className)}
      disabled={revoke.isPending}
      onClick={() => revoke.mutate(g)}
      aria-label={`Revoke ${shortKey(g.key)}`}
    >
      {busy ? "Revoking…" : "Revoke…"}
    </button>
  );
}
