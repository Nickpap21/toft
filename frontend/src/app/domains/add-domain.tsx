"use client";

import { useState, type ReactNode } from "react";
import Link from "next/link";
import { useMutation, useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { AlertTriangle, ArrowRight, Check, X } from "lucide-react";
import { ApiError } from "@/lib/api/client";
import { domainService, type Domain } from "@/lib/api/domain.service";
import { cn, possessive } from "@/lib/utils";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Segmented, cancelButton, dialogHeader, dialogText, dialogTitle, fieldInput, primaryButton } from "@/components/settings/settings-frame";
import { isWildcard, pairByDefault, recordOf, wwwOther } from "./domains-view";

// Add a domain (board: private/design/canvas/DomainRedirects.dc.html, views
// add, addwww, addboth, addone, addexisting, partial): the one dialog of the
// Domains page and of a service's Settings. It offers the other half of a
// www pair, and which of the two redirects.

/** The boards' dialog: 560px from the top, the whole screen on a phone. */
export const sheet =
  "flex flex-col overflow-hidden rounded-xl p-0 sm:top-16 sm:max-h-[calc(100dvh-96px)] sm:max-w-[560px] sm:translate-y-0 max-sm:inset-0 max-sm:h-full max-sm:max-h-none max-sm:w-full max-sm:max-w-none max-sm:translate-x-0 max-sm:translate-y-0 max-sm:rounded-none max-sm:border-0";
export const sheetFooter = "flex flex-none flex-wrap justify-end gap-2 border-t border-subtle px-4 py-2.5 max-sm:pb-[calc(10px+env(safe-area-inset-bottom))]";
export const smallButton = "touch-target inline-flex h-[30px] items-center rounded-md border border-strong bg-raised px-2.5 text-xs font-medium text-fg hover:bg-raised/70 disabled:opacity-50";
export const KINDS = [{ value: "permanent", label: "Permanent" }, { value: "temporary", label: "Temporary" }] as const;
export const KIND_HELP = "Browsers remember a permanent redirect, even after you change it: choose Temporary while you try it out.";
/** What the API said, when it is the API's to say. */
export const refusal = (err: unknown, fallback: string) => (err instanceof ApiError && err.status < 500 ? err.message : fallback);

const mono = "font-mono text-xs";

/** "→ target": how both pages write where a name that redirects sends its visitors. */
export function RedirectsTo({ to, kind }: { to: string; kind?: string }) {
  return (
    <span className="inline-flex min-w-0 flex-wrap items-center gap-1.5 text-xs text-fg/85">
      <ArrowRight className="h-[13px] w-[13px] flex-none" aria-hidden="true" />
      <span className="sr-only">Redirects to</span>
      <span className="font-mono text-fg [overflow-wrap:anywhere]">{to}</span>
      {kind && <span className="text-muted">· {kind}</span>}
    </span>
  );
}

export function AddDomain({
  svc,
  serverName,
  names,
  title,
  description,
  hostLabel,
  deployable = true,
  confirms,
  picker,
  children,
  onClose,
  onAdded,
}: {
  svc?: { id: string; name: string; server_id?: string | null };
  serverName: string;
  /** The service's names: the other half of a pair may be one already. */
  names: Pick<Domain, "id" | "hostname" | "redirect_to" | "temporary">[];
  title: string;
  description: ReactNode;
  hostLabel: string;
  /** Add and deploy is offered (not while the service deploys). */
  deployable?: boolean;
  /** The deploy asks first (a protected environment, D-55). */
  confirms: boolean;
  /** The Domains page's service field, above the name. */
  picker?: ReactNode;
  children?: ReactNode;
  onClose: () => void;
  /** Something was added; deploy: the service deploys now (D-145). */
  onAdded: (deploy: boolean) => void;
}) {
  const id = svc?.id ?? "";
  const svcName = svc?.name ?? "the service";
  const [host, setHost] = useState("");
  // null: as offered (pairByDefault), until the person ticks or unticks it.
  const [also, setAlso] = useState<boolean | null>(null);
  const [mode, setMode] = useState<"other" | "typed" | "both">("other");
  const [permanent, setPermanent] = useState(true);
  // The first of two names was added and the second refused, with why.
  const [partial, setPartial] = useState<{ first: Domain; why: string } | null>(null);
  const { data: check } = useQuery({ queryKey: ["domain-check", id], queryFn: () => domainService.check(id), enabled: !!id, staleTime: 60_000, retry: false });

  const name = host.trim().toLowerCase();
  const wild = isWildcard(name);
  const other = wwwOther(name);
  const there = names.find((d) => d.hostname === other);
  // The other half is the service's already and serves it: the name typed can redirect to it.
  const existing = there && !there.redirect_to && !there.temporary ? there : undefined;
  const offered = !!other && (!there || !!existing);
  const on = offered && (also ?? (!!existing || pairByDefault(name)));
  const two = on && !existing;
  const addr = check?.server.address ?? "";
  const blocked = wild && check && !check.server.wildcards_ok;
  const www = name.startsWith("www.") ? name : other;

  // The target goes first: the name that redirects needs its id.
  const [firstHost, secondHost] = two && mode === "typed" ? [other, name] : [name, other];
  const second = (first: Domain) => domainService.create(id, secondHost, mode === "both" ? undefined : { to: first.id, permanent });
  const done = (deploy: boolean) => {
    const what = two ? `${name} and ${other} added` : `${name} added`;
    toast.success(deploy ? what : `${what}: ${possessive(svcName)} next deploy routes ${two ? "them" : "it"}`);
    onAdded(deploy);
  };
  // The variable: Add and deploy, which deploys once everything is added.
  const add = useMutation<typeof partial, Error, boolean>({
    mutationFn: async () => {
      const first = await domainService.create(id, firstHost, on && existing ? { to: existing.id, permanent } : undefined);
      if (!two) return null;
      return second(first).then(() => null, (err: unknown) => ({ first, why: refusal(err, "The domain was not added.") }));
    },
    onSuccess: (failed, deploy) => (failed ? setPartial(failed) : done(deploy)),
  });
  const retry = useMutation({
    mutationFn: (first: Domain) => second(first),
    onSuccess: () => done(false),
    onError: (err: unknown, first) => setPartial({ first, why: refusal(err, "The domain was not added.") }),
  });
  const off = !id || !name || !!blocked || add.isPending;

  if (partial)
    return (
      <Dialog open onOpenChange={(o) => !o && !retry.isPending && onAdded(false)}>
        <DialogContent role="alertdialog" showClose={false} className={sheet}>
          <div className="min-h-0 flex-1 overflow-y-auto pb-4">
            <DialogHeader className={cn(dialogHeader, "gap-1.5 pr-5")}>
              <DialogTitle className={dialogTitle}>One of the two names was added</DialogTitle>
              <DialogDescription className={dialogText}>
                {svcName} wasn’t deployed. <span className={mono}>{firstHost}</span> is {possessive(svcName)} now and serves it from the next deploy
                {mode === "both" ? "." : "; nothing redirects to it yet."}
              </DialogDescription>
            </DialogHeader>
            <ul className="mx-5 mt-3.5 overflow-hidden rounded-lg border border-subtle text-[13px] leading-[19px]">
              <li className="flex items-start gap-2.5 px-3 py-2.5">
                <Check className="mt-[3px] h-3.5 w-3.5 flex-none text-status-running-fg" aria-hidden="true" />
                <span className="flex min-w-0 flex-col gap-px">
                  <span className="font-mono text-fg [overflow-wrap:anywhere]">{firstHost}</span>
                  <span className="text-xs text-fg/70">Added</span>
                </span>
              </li>
              <li className="flex items-start gap-2.5 border-t border-subtle bg-status-failed/5 px-3 py-2.5">
                <X className="mt-[3px] h-3.5 w-3.5 flex-none text-status-failed-fg" aria-hidden="true" />
                <span className="flex min-w-0 flex-col gap-px">
                  <span className="font-mono text-fg [overflow-wrap:anywhere]">{secondHost}</span>
                  <span role="alert" className="text-xs text-status-failed-fg">Not added: {partial.why}</span>
                </span>
              </li>
            </ul>
          </div>
          <div className={sheetFooter}>
            <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1 sm:mr-auto")} disabled={retry.isPending} onClick={() => onAdded(false)}>Close</button>
            <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1")} disabled={retry.isPending} onClick={() => retry.mutate(partial.first)}>
              {retry.isPending ? "Adding…" : "Try again"}
            </button>
            {deployable && (
              <button type="button" className={cn(primaryButton, "justify-center max-sm:order-first max-sm:basis-full")} disabled={retry.isPending} onClick={() => onAdded(true)}>
                Deploy {svcName}{confirms ? "…" : ""}
              </button>
            )}
          </div>
        </DialogContent>
      </Dialog>
    );

  return (
    <Dialog open onOpenChange={(o) => !o && !add.isPending && onClose()}>
      <DialogContent className={sheet}>
        <form
          className="flex min-h-0 flex-1 flex-col"
          onSubmit={(e) => {
            e.preventDefault();
            if (!off) add.mutate(deployable);
          }}
        >
          <div className="min-h-0 flex-1 overflow-y-auto pb-4">
            <DialogHeader className={cn(dialogHeader, "gap-1.5")}>
              <DialogTitle className={dialogTitle}>{title}</DialogTitle>
              <DialogDescription className={dialogText}>{description}</DialogDescription>
            </DialogHeader>
            <div className="flex flex-col gap-3.5 px-5 pt-4">
              {picker}
              <div className="flex flex-col gap-1.5">
                <label htmlFor="add-host" className="text-[13px] font-medium text-fg">{hostLabel}</label>
                <input
                  id="add-host"
                  value={host}
                  onChange={(e) => setHost(e.target.value)}
                  autoFocus={!picker}
                  spellCheck={false}
                  autoComplete="off"
                  placeholder="app.example.com"
                  className={cn(fieldInput, "font-mono")}
                />
                <span className="text-xs text-muted">
                  An exact name, such as <span className="font-mono">app.example.com</span>, or a wildcard, <span className="font-mono">*.example.com</span>, which
                  matches one label in front of it.
                </span>
              </div>
              {offered && (
                <>
                  <label className="flex cursor-pointer items-center gap-2.5 text-[13px] font-medium text-fg">
                    <input type="checkbox" checked={on} onChange={(e) => setAlso(e.target.checked)} className="h-4 w-4 flex-none accent-accent" />
                    <span>
                      {existing ? "Redirect it to" : "Also add"} <span className="font-mono font-normal [overflow-wrap:anywhere]">{other}</span>
                    </span>
                  </label>
                  {existing && (
                    <p className="-mt-2 pl-[26px] text-xs leading-[18px] text-muted">
                      Recommended: {other} is already {possessive(svcName)}, and one address is better for links, bookmarks and search engines. Unticked, both
                      serve {svcName}.
                    </p>
                  )}
                </>
              )}
              {two && (
                <div role="radiogroup" aria-label="How the two names answer" className="flex flex-col gap-1.5 pl-[26px] max-sm:pl-0">
                  {(
                    [
                      ["other", <><span className={mono}>{other}</span> redirects to <span className={mono}>{name}</span></>, "Recommended: the name you typed is the one people land on."],
                      ["typed", <><span className={mono}>{name}</span> redirects to <span className={mono}>{other}</span></>, ""],
                      ["both", `Both serve ${svcName}`, "Two addresses for the same pages."],
                    ] as const
                  ).map(([value, label, help]) => (
                    <label
                      key={value}
                      className="flex cursor-pointer items-start gap-2.5 rounded-lg border border-strong px-3 py-[9px] text-[13px] leading-[19px] text-fg has-[:checked]:border-accent has-[:checked]:bg-accent/10"
                    >
                      <input type="radio" name="pair" checked={mode === value} onChange={() => setMode(value)} className="mt-[3px] h-3.5 w-3.5 flex-none accent-accent" />
                      <span className="flex min-w-0 flex-col gap-px [overflow-wrap:anywhere]">
                        <span>{label}</span>
                        {help && <span className="text-xs text-muted">{help}</span>}
                      </span>
                    </label>
                  ))}
                </div>
              )}
              {on && (existing || mode !== "both") && (
                <div className="flex flex-wrap items-center gap-x-3 gap-y-2 pl-[26px] max-sm:pl-0">
                  <Segmented label="Redirect" options={KINDS} value={permanent ? "permanent" : "temporary"} onChange={(v) => setPermanent(v === "permanent")} />
                  <p className="flex-[1_1_220px] text-xs leading-[18px] text-muted">{KIND_HELP}</p>
                </div>
              )}
              {svc && (
                <div className="flex flex-col gap-1.5">
                  <span className="text-[13px] font-medium text-fg">Create {two ? "these records" : "this record"} at your DNS host</span>
                  {[name || "app.example.com", ...(two ? [other] : [])].map((h) => (
                    <div key={h} className="flex flex-wrap items-center gap-2 rounded-lg border border-subtle bg-ground px-3 py-2 font-mono text-xs text-fg [overflow-wrap:anywhere]">
                      <span>{h}</span>
                      <span className="text-muted">A</span>
                      <span>{addr || "<the server’s address>"}</span>
                    </div>
                  ))}
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      className={smallButton}
                      onClick={() =>
                        navigator.clipboard
                          ?.writeText([name || "app.example.com", ...(two ? [other] : [])].map((h) => recordOf(h, addr).replace(/ {2}/g, " ")).join("\n"))
                          .then(() => toast.success(two ? "Records copied" : "Record copied"))
                      }
                    >
                      {two ? "Copy both" : "Copy record"}
                    </button>
                    <span className="min-w-0 flex-[1_1_220px] text-xs leading-[18px] text-muted max-sm:basis-full">
                      {wild ? (
                        `One wildcard record covers every name under ${name.slice(2) || "it"} that has no record of its own.${check?.server.dns_provider ? ` The certificate comes over DNS, through ${check.server.dns_provider}.` : ""}`
                      ) : two || (on && name === www) ? (
                        <>Or a CNAME from <span className="font-mono">{www}</span> to <span className="font-mono">{www.slice(4)}</span>.</>
                      ) : (
                        "A CNAME to a name that already points here works too."
                      )}
                    </span>
                  </div>
                </div>
              )}
              {children}
              {blocked && (
                <div role="alert" className="flex gap-2.5 rounded-lg border border-status-pending/40 bg-status-pending-soft/40 p-3">
                  <AlertTriangle className="mt-0.5 h-4 w-4 flex-none text-status-pending-fg" aria-hidden="true" />
                  <div className="flex flex-col gap-1 text-[13px] leading-[19px]">
                    <p className="font-semibold text-fg">{serverName} has no DNS provider</p>
                    <p className="text-fg/85">
                      A wildcard’s certificate needs a DNS check, so {possessive(svcName)} next deploy would be refused before anything changes. Set a DNS provider on{" "}
                      {serverName} first, or use a service on a server that has one.
                    </p>
                    {svc?.server_id && check?.server.owner && (
                      <Link href={`/servers/${svc.server_id}#dns-h`} className="self-start text-[13px] text-link hover:underline">
                        DNS provider on {serverName}
                      </Link>
                    )}
                  </div>
                </div>
              )}
              {add.error && (
                <p role="alert" className="rounded-lg bg-status-failed-soft px-3 py-2 text-[13px] text-status-failed-fg">
                  {refusal(add.error, "The domain was not added.")}
                </p>
              )}
            </div>
          </div>
          <div className={sheetFooter}>
            <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1 sm:mr-auto")} onClick={onClose} disabled={add.isPending}>Cancel</button>
            {deployable && (
              <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1")} onClick={() => add.mutate(false)} disabled={off}>
                Add only
              </button>
            )}
            <button type="submit" className={cn(primaryButton, "justify-center max-sm:order-first max-sm:basis-full")} disabled={off}>
              {add.isPending ? "Adding…" : deployable ? `Add ${two ? "both " : ""}and deploy ${svcName}${confirms ? "…" : ""}` : two ? "Add both" : "Add domain"}
            </button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
