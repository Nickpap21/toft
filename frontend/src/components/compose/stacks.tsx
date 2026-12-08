"use client";

import { useState } from "react";
import Link from "next/link";
import { toast } from "sonner";
import { CheckNowButton } from "@/components/compose/check-now";
import { serviceHref } from "@/components/home/home";
import { useAuth } from "@/context/AuthContext";
import type { components } from "@/lib/api/schema";

type ComposeStack = components["schemas"]["ComposeStack"];

const focus = "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-focus";
const button = `touch-target inline-flex min-h-8 items-center justify-center gap-1.5 rounded-lg py-1 border border-strong bg-raised px-3 text-[13px] font-medium text-fg hover:border-muted disabled:opacity-60 max-sm:w-full ${focus}`;

/** Needs you's compose_unreviewed stacks (board ComposeAllowlist): each with
 *  the keys no grant allows and one thing to do. */
export function ComposeStackList({ stacks }: { stacks: ComposeStack[] }) {
  return (
    <ul className="mt-2.5 flex flex-col rounded-lg border border-subtle">
      {stacks.map((st) => (
        <StackRow key={st.service_id} st={st} />
      ))}
    </ul>
  );
}

function StackRow({ st }: { st: ComposeStack }) {
  const { user, switchOrg } = useAuth();
  const [switching, setSwitching] = useState(false);
  const own = st.org_id === user?.orgId;
  const member = (user?.orgs ?? []).some((o) => o.org_id === st.org_id);
  const name = st.project ? `${st.project} / ${st.service}` : st.service;
  const href = st.project_id ? `${serviceHref(st.project_id, st.service_id)}?tab=settings#set-policy` : serviceHref("", st.service_id);
  const open = async () => {
    setSwitching(true);
    try {
      await switchOrg(st.org_id, href);
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : "Failed to switch workspace");
      setSwitching(false);
    }
  };
  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-subtle px-3 py-2.5 first:border-t-0">
      <span className="flex min-w-0 flex-1 items-baseline gap-1.5">
        <span className="text-sm font-medium text-fg [overflow-wrap:anywhere]">{name}</span>
        {!own && <span className="min-w-0 text-xs text-muted [overflow-wrap:anywhere]">· {st.org}</span>}
      </span>
      <span className="flex flex-wrap items-center gap-2 max-sm:w-full">
        {st.not_checked ? (
          <span className="text-xs text-status-pending-fg">Not checked since the upgrade</span>
        ) : (
          st.keys.map((k) => (
            <code key={k} className="rounded border border-subtle bg-raised px-1.5 py-0.5 font-mono text-xs text-fg">
              {k}
            </code>
          ))
        )}
        {own && st.not_checked && st.from_repository ? (
          <CheckNowButton serviceId={st.service_id} name={name} className={button} />
        ) : own ? (
          <Link href={href} className={button}>
            Open settings
          </Link>
        ) : member ? (
          <button type="button" className={button} disabled={switching} onClick={open}>
            {switching ? "Switching…" : `Switch to ${st.org}`}
          </button>
        ) : null}
      </span>
    </li>
  );
}
