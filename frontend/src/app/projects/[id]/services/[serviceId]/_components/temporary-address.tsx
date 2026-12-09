"use client";

import { useState, type ReactNode } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { AlertTriangle, Info, Lock } from "lucide-react";
import { domainService, type Protection, type TemporaryAddress, type TemporaryCreated } from "@/lib/api/domain.service";
import type { Service } from "@/lib/api/service.service";
import { cn, possessive } from "@/lib/utils";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { cancelButton, dialogHeader, dialogText, dialogTitle, primaryButton } from "@/components/settings/settings-frame";
import { refusal, sheet, sheetFooter, smallButton } from "@/app/domains/add-domain";

// A temporary (sslip.io) address for a service that exists (board:
// private/design/canvas/TemporaryAddress.dc.html; plan
// 2026-12-09-temporary-address): the dialog that adds it, with a login or an
// allowlist in front of a service that needs one, the login shown once, the
// line under its row, and the reason a service gets none.

const mono = "font-mono text-xs";
const note = "flex items-start gap-2 rounded-lg border border-subtle bg-ground px-3 py-2.5 text-xs leading-[18px] text-fg/70";
const record = "flex flex-wrap items-center gap-2 rounded-lg border border-subtle bg-ground px-3 py-2 font-mono text-xs text-fg [overflow-wrap:anywhere]";
const link = "text-link underline underline-offset-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus";
const CERTIFICATE = "sslip.io’s names share one limit at Let’s Encrypt, so that can take hours.";
const FIRST_LOOK = "Public, for a first look. Use a real domain for anything with logins.";

/** What adding a temporary address to the service would do now. */
export const useTemporaryAddress = (serviceId: string, enabled: boolean) =>
  useQuery({ queryKey: ["temporary-address", serviceId], queryFn: () => domainService.temporary(serviceId), enabled, retry: false });

const isTool = (service: Service) => service.kind === "tool";
const allowlist = (service: Service) => service.ip_allowlist ?? [];
/** A login in front of it: its temporary name answers over HTTPS only. */
export const behindLogin = (service: Service) => !!service.basic_auth_user;

const AccessControl = ({ onClick }: { onClick?: () => void }) => (
  <a
    href="#set-access"
    onClick={() => {
      // Settings jumps on hashchange: the same hash twice wouldn't fire one.
      if (location.hash === "#set-access") history.replaceState(null, "", location.pathname + location.search);
      onClick?.();
    }}
    className={link}
  >
    Access control
  </a>
);

/** Why the service gets no temporary address, under the card's header. */
export function NoTemporaryAddress({ service, serverName, reason }: { service: Service; serverName: string; reason: TemporaryAddress["reason"] | "unknown" }) {
  if (reason !== "no_http_port" && reason !== "no_public_address" && reason !== "unknown") return null;
  return (
    <div role="note" className="flex items-start gap-2.5 border-b border-subtle bg-ground px-4 py-3 text-muted">
      <Info className="mt-0.5 h-[15px] w-[15px] flex-none" aria-hidden="true" />
      <p className="max-w-[760px] text-[13px] leading-5 text-fg/70">
        <b className="font-medium text-fg">No temporary address for {service.name}.</b>{" "}
        {reason === "unknown"
          ? "Toft couldn’t check whether it can have one. Reload the page to try again."
          : reason === "no_http_port"
          ? `Its port (${service.port}) doesn’t speak HTTP, so a web address would have nothing to open.`
          : `${serverName} has no public IPv4 address for an sslip.io name to point at. A domain of your own still works.`}
      </p>
    </div>
  );
}

/** The line under a temporary name: what stands in front of it. */
export function TemporaryLine({ service }: { service: Service }) {
  const allowed = allowlist(service);
  const one = allowed.length === 1 && (!allowed[0].includes("/") || allowed[0].endsWith("/32"));
  const locked = "mt-1 flex max-w-[520px] items-start gap-1.5 text-xs leading-[18px] text-fg/70";
  if (behindLogin(service))
    return (
      <span className={locked}>
        <Lock className="mt-[3px] h-[13px] w-[13px] flex-none" aria-hidden="true" />
        <span>
          Behind a login (user <span className="font-mono text-fg/85">{service.basic_auth_user}</span>), set under <AccessControl />. For a first look: use a real
          domain for anything you keep.
        </span>
      </span>
    );
  if (allowed.length > 0)
    return (
      <span className={locked}>
        <Lock className="mt-[3px] h-[13px] w-[13px] flex-none" aria-hidden="true" />
        <span>
          Only from{" "}
          {allowed.length === 1 ? <span className="font-mono text-fg/85">{allowed[0]}</span> : `the ${allowed.length} ranges of its IP allowlist`}, set under{" "}
          <AccessControl />{one ? ": it stops working if your address changes" : ""}. For a first look: use a real domain for anything you keep.
        </span>
      </span>
    );
  if (isTool(service))
    return (
      <span className="mt-1 flex max-w-[520px] items-start gap-1.5 text-xs leading-[18px] text-fg/85">
        <AlertTriangle className="mt-[3px] h-[13px] w-[13px] flex-none text-status-pending-fg" aria-hidden="true" />
        <span>
          <b className="font-medium text-status-pending-fg">Anyone can reach this.</b> Open through Toft is coming. Until then, put a login or an IP allowlist in
          front of it under <AccessControl />.
        </span>
      </span>
    );
  return <span className="mt-0.5 block text-xs text-muted">{FIRST_LOOK}</span>;
}

type Choice = Protection | "none";

export function AddTemporaryAddress({
  service,
  serviceId,
  serverName,
  info: opened,
  deployable,
  confirms,
  onClose,
  onAdded,
}: {
  service: Service;
  serviceId: string;
  serverName: string;
  info: TemporaryAddress;
  /** Add and deploy is offered (not while the service deploys). */
  deployable: boolean;
  /** The deploy asks first (a protected environment, D-55). */
  confirms: boolean;
  onClose: () => void;
  /** It was added; deploy: the service deploys now. */
  onAdded: (deploy: boolean) => void;
}) {
  const name = service.name;
  // What it opened with: a refetch mustn't change the form under the reader.
  const [info] = useState(opened);
  const required = info.protection === "required";
  const [choice, setChoice] = useState<Choice>(info.protection ? "login" : "none");
  // Added behind a login: shown once, and the deploy waits for Done.
  const [shown, setShown] = useState<{ host: string; user: string; password: string; deploy: boolean } | null>(null);
  const add = useMutation<TemporaryCreated, Error, boolean>({
    mutationFn: () => domainService.createTemporary(serviceId, choice === "none" ? undefined : choice),
    onSuccess: (d, deploy) => {
      if (d.login) return setShown({ host: d.hostname, ...d.login, deploy });
      toast.success(deploy ? `${d.hostname} added` : `${d.hostname} added: ${possessive(name)} next deploy routes it`);
      onAdded(deploy);
    },
  });
  const copy = (text: string, what: string) =>
    (navigator.clipboard?.writeText(text) ?? Promise.reject()).then(
      () => toast.success(`${what} copied`),
      () => toast.error("Couldn’t copy: select it and copy it"),
    );

  // Nothing to add (it has one, or can't): the card says which.
  if (info.reason) return null;
  if (shown)
    return (
      <Dialog open onOpenChange={(o) => !o && onAdded(shown.deploy)}>
        <DialogContent className={sheet} showClose={false} onInteractOutside={(e) => e.preventDefault()} onEscapeKeyDown={(e) => e.preventDefault()}>
          <div className="min-h-0 flex-1 overflow-y-auto pb-4">
            <DialogHeader className={cn(dialogHeader, "gap-1.5 pr-5")}>
              <DialogTitle className={dialogTitle}>The login for {possessive(name)} address</DialogTitle>
              <DialogDescription className={dialogText}>
                Shown once. Toft keeps the password sealed and can’t show it again: copy it now. You can set a new one under Access control.
              </DialogDescription>
            </DialogHeader>
            <div className="flex flex-col gap-3.5 px-5 pt-4">
              <div className="flex flex-col gap-1.5">
                {([["User", shown.user], ["Password", shown.password]] as const).map(([k, v]) => (
                  <div key={k} className={record}>
                    <span className="flex-[0_0_72px] text-muted">{k}</span>
                    <span className="min-w-0 select-all">{v}</span>
                    <button type="button" className={cn(smallButton, "ml-auto font-sans")} aria-label={`Copy the ${k.toLowerCase()}`} onClick={() => copy(v, k)}>
                      Copy
                    </button>
                  </div>
                ))}
              </div>
              <p className={note}>
                <Info className="mt-0.5 h-3.5 w-3.5 flex-none" aria-hidden="true" />
                <span>
                  <span className="font-mono text-fg/85 [overflow-wrap:anywhere]">{shown.host}</span> asks for it once {name} is deployed and the certificate is
                  issued. Until then the address doesn’t answer: a password never crosses plain HTTP.
                </span>
              </p>
            </div>
          </div>
          <div className={sheetFooter}>
            <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1")} onClick={() => copy(`${shown.user}\n${shown.password}`, "User and password")}>
              Copy both
            </button>
            <button type="button" className={cn(primaryButton, "justify-center max-sm:order-first max-sm:basis-full")} onClick={() => onAdded(shown.deploy)}>
              Done
            </button>
          </div>
        </DialogContent>
      </Dialog>
    );

  const options: [Choice, ReactNode, string, boolean][] = [
    [
      "login",
      "Add with a login",
      `Toft puts basic auth in front of ${name}, with a password it makes and shows you once. The address then answers over HTTPS only, once its certificate is issued: ${CERTIFICATE}`,
      false,
    ],
    [
      "caller_address",
      info.caller_address ? <>Only from my address (<span className={mono}>{info.caller_address}</span>)</> : "Only from my address",
      info.caller_address
        ? "Toft sets an IP allowlist with this one address, and the name answers over HTTP at once. It stops working if your address changes."
        : "Toft doesn’t see you at a public IPv4 address, so it can’t allow only yours.",
      !info.caller_address,
    ],
    ...(required ? [] : ([["none", "Add without protection", "Anyone can reach this. Open through Toft is coming.", false]] as [Choice, ReactNode, string, boolean][])),
  ];

  return (
    <Dialog open onOpenChange={(o) => !o && !add.isPending && onClose()}>
      <DialogContent className={sheet} showClose={false}>
        <form
          className="flex min-h-0 flex-1 flex-col"
          onSubmit={(e) => {
            e.preventDefault();
            if (!add.isPending) add.mutate(deployable);
          }}
        >
          <div className="min-h-0 flex-1 overflow-y-auto pb-4">
            <DialogHeader className={cn(dialogHeader, "gap-1.5")}>
              <DialogTitle className={dialogTitle}>Add a temporary address to {name}</DialogTitle>
              <DialogDescription className={dialogText}>
                A name under sslip.io that already points at {serverName}: nothing to set up at a DNS host. Traefik starts routing it to {name} at{" "}
                {possessive(name)} next deploy.
              </DialogDescription>
            </DialogHeader>
            <div className="flex flex-col gap-3.5 px-5 pt-4">
              <div className="flex flex-col gap-1.5">
                <span className="text-[13px] font-medium text-fg">Address</span>
                <div className={record}>{info.hostname}</div>
              </div>
              {info.protection ? (
                <>
                  <div role="note" className="flex gap-2.5 rounded-lg border border-status-pending/45 bg-status-pending/[0.07] p-3 text-[13px] leading-[19px] text-fg/85">
                    <AlertTriangle className="mt-px h-4 w-4 flex-none text-status-pending-fg" aria-hidden="true" />
                    <span>
                      <b className="block font-medium text-fg">{required ? `${name} has no login of its own` : `${name} is an admin tool`}</b>
                      {required
                        ? "Anyone who finds the address reaches everything in it, so a temporary address needs a login or an IP allowlist in front of it."
                        : `Admin tools reach your data, and this address is public: anyone who finds it reaches ${possessive(name)} sign-in page.`}
                    </span>
                  </div>
                  <div className="flex flex-col gap-1.5">
                    <span id="ta-protection" className="text-[13px] font-medium text-fg">
                      Protection
                      {required && <span className="ml-2 rounded bg-status-pending-soft px-1.5 py-px text-[11px] font-medium text-status-pending-fg">Required</span>}
                    </span>
                    <div role="radiogroup" aria-labelledby="ta-protection" className="flex flex-col gap-1.5">
                      {options.map(([value, label, help, off]) => (
                        <label
                          key={value}
                          className={cn(
                            "flex items-start gap-2.5 rounded-lg border border-strong px-3 py-[9px] text-[13px] leading-[19px] text-fg has-[:checked]:border-accent has-[:checked]:bg-accent/10",
                            off ? "opacity-60" : "cursor-pointer",
                          )}
                        >
                          <input
                            type="radio"
                            name="protection"
                            checked={choice === value}
                            disabled={off || add.isPending}
                            onChange={() => setChoice(value)}
                            className="mt-[3px] h-3.5 w-3.5 flex-none accent-accent"
                          />
                          <span className="flex min-w-0 flex-col gap-px">
                            <span className="font-medium">{label}</span>
                            <span className="text-xs leading-[18px] text-muted">{help}</span>
                          </span>
                        </label>
                      ))}
                    </div>
                    <p className="text-xs leading-[18px] text-muted">
                      A login of your own, or more addresses: set them under <AccessControl onClick={() => !add.isPending && onClose()} />
                      {required ? " first, then add the address." : "."}
                    </p>
                  </div>
                </>
              ) : (
                <p className={note}>
                  <Info className="mt-0.5 h-3.5 w-3.5 flex-none" aria-hidden="true" />
                  {behindLogin(service) ? (
                    <span>
                      <b className="block font-medium text-fg">Behind {possessive(name)} login (user <span className="font-mono">{service.basic_auth_user}</span>). For a first look.</b>
                      It answers over HTTPS only, once its certificate is issued: {CERTIFICATE}
                    </span>
                  ) : allowlist(service).length > 0 ? (
                    <span>
                      <b className="block font-medium text-fg">Only from {possessive(name)} IP allowlist. For a first look.</b>
                      It answers over HTTP right after the deploy, and over HTTPS once its certificate is issued: {CERTIFICATE}
                    </span>
                  ) : (
                    <span>
                      <b className="block font-medium text-fg">{FIRST_LOOK}</b>
                      It answers over HTTP right after the deploy, and over HTTPS once its certificate is issued: {CERTIFICATE}
                    </span>
                  )}
                </p>
              )}
              {add.error && (
                <p role="alert" className="rounded-lg bg-status-failed-soft px-3 py-2 text-[13px] text-status-failed-fg">
                  {refusal(add.error, "The address was not added.")}
                </p>
              )}
            </div>
          </div>
          <div className={sheetFooter}>
            <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1 sm:mr-auto")} onClick={onClose} disabled={add.isPending}>Cancel</button>
            {deployable && (
              <button type="button" className={cn(cancelButton, "justify-center max-sm:flex-1")} onClick={() => add.mutate(false)} disabled={add.isPending}>
                Add only
              </button>
            )}
            <button type="submit" className={cn(primaryButton, "justify-center max-sm:order-first max-sm:basis-full")} disabled={add.isPending}>
              {add.isPending ? "Adding…" : deployable ? `Add and deploy ${name}${confirms ? "…" : ""}` : "Add address"}
            </button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
