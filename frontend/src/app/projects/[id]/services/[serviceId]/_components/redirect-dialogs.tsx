"use client";

import { useState, type ReactNode } from "react";
import { useMutation } from "@tanstack/react-query";
import { toast } from "sonner";
import { AlertTriangle, Info, XCircle } from "lucide-react";
import { domainService, type Domain } from "@/lib/api/domain.service";
import { cn, possessive } from "@/lib/utils";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Segmented, cancelButton, dialogHeader, dialogText, dialogTitle, fieldInput, primaryButton } from "@/components/settings/settings-frame";
import { KINDS, KIND_HELP, RedirectsTo, refusal, sheet, sheetFooter, smallButton } from "@/app/domains/add-domain";

// Settings → Domains' redirect dialogs (board:
// private/design/canvas/DomainRedirects.dc.html, views redirect, redirecterr,
// serve, refused). A redirect, like every domain change, takes effect at the
// service's next deploy, so each save offers the deploy.

/** A redirect's target serves the app itself, under a name of its own. */
export const canTarget = (t: Domain) => !t.redirect_to && !t.temporary && !t.hostname.startsWith("*.");

const mono = "font-mono text-xs";
const note = "flex items-start gap-2 rounded-lg border border-subtle bg-ground px-3 py-2.5 text-xs leading-[18px] text-fg/70";

interface Common {
  d: Domain;
  serviceId: string;
  /** The service's name. */
  name: string;
  /** Save and deploy is offered (not while the service deploys). */
  deployable: boolean;
  /** The deploy asks first (a protected environment, D-55). */
  confirms: boolean;
  onClose: () => void;
  /** deploy: the service deploys now. */
  onSaved: (deploy: boolean) => void;
}

function Sheet({
  title,
  description,
  pending,
  disabled,
  deployable,
  confirms,
  name,
  onClose,
  onSave,
  children,
}: Pick<Common, "name" | "deployable" | "confirms" | "onClose"> & {
  title: string;
  description: ReactNode;
  pending: boolean;
  disabled?: boolean;
  onSave: (deploy: boolean) => void;
  children: ReactNode;
}) {
  return (
    <Dialog open onOpenChange={(o) => !o && !pending && onClose()}>
      <DialogContent className={sheet}>
        <form
          className="flex min-h-0 flex-1 flex-col"
          onSubmit={(e) => {
            e.preventDefault();
            if (!pending && !disabled) onSave(deployable);
          }}
        >
          <div className="min-h-0 flex-1 overflow-y-auto pb-4">
            <DialogHeader className={cn(dialogHeader, "gap-1.5")}>
              <DialogTitle className={cn(dialogTitle, "[overflow-wrap:anywhere]")}>{title}</DialogTitle>
              <DialogDescription className={dialogText}>{description}</DialogDescription>
            </DialogHeader>
            <div className="flex flex-col gap-3.5 px-5 pt-4">{children}</div>
          </div>
          <div className={sheetFooter}>
            <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1 sm:mr-auto")} onClick={onClose} disabled={pending}>Cancel</button>
            {deployable && (
              <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1")} onClick={() => onSave(false)} disabled={pending || disabled}>
                Save only
              </button>
            )}
            <button type="submit" className={cn(primaryButton, "justify-center max-sm:order-first max-sm:basis-full")} disabled={pending || disabled}>
              {pending ? "Saving…" : deployable ? `Save and deploy ${name}${confirms ? "…" : ""}` : "Save"}
            </button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** Redirect to…: the target, among the service's names that serve it, and the kind. */
export function RedirectDialog({ d, list, onRefused, ...rest }: Common & { list: Domain[]; /** A refusal: the list is read again. */ onRefused: () => void }) {
  const { serviceId, name, onSaved } = rest;
  const targets = list.filter((t) => t.id !== d.id && canTarget(t));
  const [picked, setPicked] = useState(d.redirect_to ?? "");
  const to = targets.find((t) => t.id === picked) ?? targets[0];
  const [permanent, setPermanent] = useState(d.redirect_to ? d.redirect_permanent : true);
  // The target the API refused, and why: its row may say more once read again.
  const [refused, setRefused] = useState<{ id: string; why: string } | null>(null);
  const save = useMutation<Domain, Error, boolean>({
    mutationFn: () => domainService.setRedirect(serviceId, d.id, to.id, permanent),
    onMutate: () => setRefused(null),
    onSuccess: (_d, deploy) => {
      toast.success(`${d.hostname} redirects to ${to.hostname}${deploy ? "" : ` from ${possessive(name)} next deploy`}`);
      onSaved(deploy);
    },
    onError: (err) => {
      setRefused({ id: to.id, why: refusal(err, "The redirect was not saved.") });
      onRefused();
    },
  });
  const was = list.find((t) => t.id === refused?.id);
  const wasTo = list.find((t) => t.id === was?.redirect_to)?.hostname;

  return (
    <Sheet
      {...rest}
      title={`Redirect ${d.hostname}`}
      description={<>Its visitors go to another of {possessive(name)} names. It keeps its own certificate, and Traefik starts redirecting at {possessive(name)} next deploy.</>}
      pending={save.isPending}
      disabled={!to}
      onSave={(deploy) => save.mutate(deploy)}
    >
      {refused && (
        <div role="alert" className="flex gap-2.5 rounded-lg border border-status-failed/35 bg-status-failed/5 p-3 text-[13px] leading-[19px] text-fg/85">
          <XCircle className="mt-px h-4 w-4 flex-none text-status-failed-fg" aria-hidden="true" />
          {was && wasTo ? (
            <span>
              <b className="block font-medium text-fg">Not saved: {was.hostname} redirects now</b>
              It goes to <span className={mono}>{wasTo}</span>, and a redirect can’t lead to another redirect. Pick a name that serves {name}.
            </span>
          ) : (
            <span>
              <b className="block font-medium text-fg">Not saved</b>
              {refused.why}
            </span>
          )}
        </div>
      )}
      <div className="flex flex-col gap-1.5">
        <label htmlFor="redirect-to" className="text-[13px] font-medium text-fg">To</label>
        <select id="redirect-to" value={to?.id ?? ""} onChange={(e) => setPicked(e.target.value)} disabled={save.isPending} className={cn(fieldInput, "px-2 font-mono")}>
          {targets.map((t) => (
            <option key={t.id} value={t.id}>{t.hostname}</option>
          ))}
        </select>
        <span className="text-xs leading-[18px] text-muted">
          {possessive(name)} names that serve it. A name that redirects, a wildcard or a temporary sslip.io name can’t be a target.
        </span>
      </div>
      <div className="flex flex-col gap-1.5">
        <span className="text-[13px] font-medium text-fg">Kind</span>
        <Segmented label="Kind" options={KINDS} value={permanent ? "permanent" : "temporary"} onChange={(v) => setPermanent(v === "permanent")} disabled={save.isPending} />
        <span className="text-xs leading-[18px] text-muted">{KIND_HELP}</span>
      </div>
      {to && (
        <p className={note}>
          <Info className="mt-0.5 h-3.5 w-3.5 flex-none" aria-hidden="true" />
          <span className="min-w-0 [overflow-wrap:anywhere]">
            The path and query go along: <span className="font-mono text-fg/85">http://{d.hostname}/cart?item=4</span> lands on{" "}
            <span className="font-mono text-fg/85">https://{to.hostname}/cart?item=4</span> in one step. Basic auth and the IP allowlist apply on{" "}
            <span className="font-mono text-fg/85">{to.hostname}</span>, after the redirect.
          </span>
        </p>
      )}
    </Sheet>
  );
}

/** Serve the app: the name stops redirecting. to: where it sends its visitors now. */
export function ServeDialog({ d, to, ...rest }: Common & { to: string }) {
  const { serviceId, name, onSaved } = rest;
  const save = useMutation<Domain, Error, boolean>({
    mutationFn: () => domainService.setRedirect(serviceId, d.id, null),
    onSuccess: (_d, deploy) => {
      toast.success(`${d.hostname} serves ${name} again${deploy ? "" : ` from ${possessive(name)} next deploy`}`);
      onSaved(deploy);
    },
  });
  return (
    <Sheet
      {...rest}
      title={`Serve the app on ${d.hostname}`}
      description={<>From {possessive(name)} next deploy it shows {name} itself, instead of sending its visitors to <span className={mono}>{to}</span>.</>}
      pending={save.isPending}
      onSave={(deploy) => save.mutate(deploy)}
    >
      {d.redirect_permanent && (
        <p className={note}>
          <Info className="mt-0.5 h-3.5 w-3.5 flex-none" aria-hidden="true" />
          <span className="min-w-0 [overflow-wrap:anywhere]">
            Its redirect was permanent, so browsers that visited it may keep going to <span className="font-mono text-fg/85">{to}</span> until they forget it. Nothing on
            the server can clear that.
          </span>
        </p>
      )}
      {save.error && (
        <p role="alert" className="rounded-lg bg-status-failed-soft px-3 py-2 text-[13px] text-status-failed-fg">
          {refusal(save.error, "The change was not saved.")}
        </p>
      )}
    </Sheet>
  );
}

const WORDS = ["", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"];

/** A name others redirect to can't be removed: each of them serves the app or goes first. */
export function RefusedRemoval({
  d,
  sources,
  serviceId,
  name,
  onClose,
  onChanged,
}: Pick<Common, "d" | "serviceId" | "name" | "onClose"> & { sources: Domain[]; onChanged: () => void }) {
  const act = useMutation<unknown, Error, { s: Domain; remove: boolean }>({
    mutationFn: ({ s, remove }) => (remove ? domainService.delete(serviceId, s.id) : domainService.setRedirect(serviceId, s.id, null)),
    onSuccess: (_r, { s, remove }) => {
      toast.success(remove ? `${s.hostname} removed` : `${s.hostname} serves ${name} again from ${possessive(name)} next deploy`);
      onChanged();
    },
    onError: (err, { remove }) => toast.error(refusal(err, remove ? "The domain was not removed." : "The change was not saved.")),
  });
  const busy = (s: Domain, remove: boolean) => act.isPending && act.variables.s.id === s.id && act.variables.remove === remove;
  const one = sources.length === 1;
  return (
    <Dialog open onOpenChange={(o) => !o && !act.isPending && onClose()}>
      <DialogContent role="alertdialog" showClose={false} className={sheet}>
        <div className="min-h-0 flex-1 overflow-y-auto pb-4">
          <div className="flex items-start gap-3 px-5 pt-[18px]">
            <span aria-hidden="true" className="flex h-9 w-9 flex-none items-center justify-center rounded-full bg-status-failed/15 text-status-failed-fg">
              <AlertTriangle className="h-[18px] w-[18px]" />
            </span>
            <DialogHeader className="mb-0 flex min-w-0 flex-col gap-1 text-left">
              <DialogTitle className={cn(dialogTitle, "[overflow-wrap:anywhere]")}>Can’t remove {d.hostname}</DialogTitle>
              <DialogDescription className={dialogText}>
                {WORDS[sources.length] ?? sources.length} of {possessive(name)} names {one ? "redirects" : "redirect"} to it, and would send {one ? "its" : "their"}{" "}
                visitors nowhere. Nothing was changed. Make {one ? "it" : "each"} serve the app or remove it, then remove <span className={mono}>{d.hostname}</span>.
              </DialogDescription>
            </DialogHeader>
          </div>
          <div className="mx-5 mt-3.5 overflow-hidden rounded-lg border border-status-failed/35 bg-status-failed/5">
            <div className="flex items-center gap-2 border-b border-status-failed/20 px-3 py-2 text-xs font-medium text-status-failed-fg">
              <span>Redirecting here</span>
              <span className="font-mono font-normal text-muted">{sources.length}</span>
            </div>
            <ul>
              {sources.map((s) => (
                <li key={s.id} className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-t border-subtle px-3 py-2.5 first:border-t-0">
                  <span className="flex min-w-0 flex-[1_1_220px] flex-col gap-0.5">
                    <span className="font-mono text-[13px] text-fg [overflow-wrap:anywhere]">{s.hostname}</span>
                    <RedirectsTo to={d.hostname} kind={s.redirect_permanent ? "permanent" : "temporary"} />
                  </span>
                  <span className="inline-flex gap-1">
                    <button type="button" className={smallButton} disabled={act.isPending} aria-label={busy(s, false) ? `Saving… ${s.hostname}` : `Serve the app on ${s.hostname}`} onClick={() => act.mutate({ s, remove: false })}>
                      {busy(s, false) ? "Saving…" : "Serve the app"}
                    </button>
                    <button
                      type="button"
                      className={cn(smallButton, "border-transparent bg-transparent text-fg/80 hover:bg-raised")}
                      disabled={act.isPending}
                      aria-label={busy(s, true) ? `Removing… ${s.hostname}` : `Remove ${s.hostname}`}
                      onClick={() => act.mutate({ s, remove: true })}
                    >
                      {busy(s, true) ? "Removing…" : "Remove"}
                    </button>
                  </span>
                </li>
              ))}
            </ul>
          </div>
        </div>
        <div className={sheetFooter}>
          <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1")} disabled={act.isPending} onClick={onClose}>Close</button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
