"use client";

import { useState } from "react";
import {
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { toast } from "sonner";
import Link from "next/link";
import {
  AlertTriangle,
  Check,
  CircleCheck,
  CircleX,
  GitCommitHorizontal,
  Info,
  Loader2,
  RotateCcw,
} from "lucide-react";
import {
  ALLOW_KEY_WHY,
  GRANT_EXCEPTION_WHY,
  REVOKE_EXCEPTION_WHY,
  useReauth,
} from "@/components/reauth";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { PolicyViolationList } from "@/components/ui/policy-violations";
import { ApiError, changedSinceRead } from "@/lib/api/client";
import {
  deployPolicyService,
  type PolicyViolation,
  type ServiceDeployPolicy,
  type UnreviewedFinding,
} from "@/lib/api/deploypolicy.service";
import { projectQuery } from "@/lib/queries";
import { ago } from "@/lib/time";
import { useNow } from "@/components/servers/agent-card";
import { cn, formatDateTime } from "@/lib/utils";

export const deployPolicyQueryKey = (serviceId: string) =>
  ["deploy-policy", serviceId] as const;

/** A project's compose key grants, read by its settings' card. */
export const composeKeyGrantsQueryKey = (projectId: string) =>
  ["compose-key-grants", projectId] as const;

/** The service's deploy policy status, shared by this card and the settings
 *  tab's Domain routing card (which reads compose_services from it). */
export const deployPolicyQuery = (serviceId: string) =>
  queryOptions({
    queryKey: deployPolicyQueryKey(serviceId),
    queryFn: () => deployPolicyService.getForService(serviceId),
    staleTime: 15_000,
    retry: false,
    // Check now runs in the background: follow it until it ends.
    refetchInterval: (q) =>
      q.state.data?.compose_check?.state === "checking" ? 2_000 : false,
  });

/** The chip in the Deploy policy card's header. */
export function policyChip(
  policy: ServiceDeployPolicy | undefined,
): {
  text: string;
  tone: "running" | "building" | "pending" | "failed" | "neutral";
} | null {
  if (!policy) return null;
  const run = policy.compose_check?.state;
  if (run === "checking") return { text: "Checking", tone: "building" };
  if (run === "failed") return { text: "Check failed", tone: "failed" };
  if (run === "refused") return { text: "Refused", tone: "failed" };
  if (pendingValues(policy).length > 0 && policy.violations.every((v) => v.state === "pending"))
    return { text: "Waiting for an operator", tone: "pending" };
  if (policy.violations.length > 0)
    return policy.mode === "warn"
      ? { text: "Would be refused", tone: "pending" }
      : { text: "Refused", tone: "failed" };
  if (policy.not_checked)
    return { text: policy.compose_checked_at_deploy ? "Not checked since the upgrade" : "Not checked yet", tone: "pending" };
  const keys = notAllowed(policy).length;
  if (keys > 0)
    return policy.mode === "warn"
      ? { text: `${keys} not reviewed`, tone: "pending" }
      : { text: `${keys} refused from the next release`, tone: "pending" };
  if (policy.compose_checked_at_deploy && !policy.last_deploy_check)
    return { text: "Checked at deploy", tone: "neutral" };
  if (policy.allowed.length > 0)
    return { text: "Passes with an exception", tone: "running" };
  return { text: "Passes", tone: "running" };
}

/** The compose allowlist's findings no grant of the project allows. */
const notAllowed = (p: ServiceDeployPolicy) => p.unreviewed.filter((f) => !f.grant);

/** A finding's key without its service or list positions: ports, build.cache_to. */
export const shortKey = (f: { field: string; service?: string }) => {
  const k = f.field.replace(/\[\d+\]/g, "");
  return f.service ? k.replace(`services.${f.service}.`, "") : k;
};

/** Every violation the card knows of: the saved configuration's, and for a
 *  compose file from a repository what its last deploy found. */
const allViolations = (p: ServiceDeployPolicy): PolicyViolation[] => [
  ...p.allowed,
  ...p.violations,
  ...(p.last_deploy_check?.violations ?? []),
];

/** Values the exception approved, and values of its rules it didn't (D-124). */
const pinnedRows = (p: ServiceDeployPolicy) =>
  allViolations(p).filter((v) => v.state === "pinned" || v.state === "pending");

const pendingValues = (p: ServiceDeployPolicy) =>
  pinnedRows(p).filter((v) => v.state === "pending");

/** What a value runs with: the compose service and its image, or the
 *  service's image or repository. */
const runs = (v: { service?: string; image?: string }) =>
  [
    v.service,
    v.image && v.service && !v.image.startsWith("build ")
      ? `image ${v.image}`
      : v.image,
  ]
    .filter(Boolean)
    .join(" · ");

/**
 * The service's deploy policy status (D-19): what its saved configuration
 * would be refused for on the next deploy, its exception, and the compose
 * keys outside the allowlist's defaults with what the project allows. The
 * body of the Settings tab's Deploy policy card; DeployPolicyActions is its
 * head's buttons.
 */
export function DeployPolicyBody({
  serviceId,
  name,
  projectId,
  compose,
}: {
  serviceId: string;
  name: string;
  projectId: string;
  /** A docker-compose service: the compose keys apply to it. */
  compose: boolean;
}) {
  const {
    data: policy,
    isLoading,
    isError,
  } = useQuery(deployPolicyQuery(serviceId));
  const { data: project } = useQuery(projectQuery(projectId));
  const projectName = project?.name ?? "the project";
  const [allowing, setAllowing] = useState<UnreviewedFinding | null>(null);
  const now = useNow(30_000);
  const current = policy ? pinnedRows(policy) : [];
  // Values the exception approved that the service no longer has, so a
  // replaced value shows what it replaced.
  const replaced: PolicyViolation[] = (policy?.exception?.allowed_values ?? []).filter(
    (a) =>
      !current.some(
        (r) =>
          r.state === "pinned" &&
          r.rule === a.rule &&
          r.service === a.service &&
          r.field === a.field &&
          r.value === a.value &&
          r.image === a.image,
      ),
  );
  const rows = [...current, ...replaced];
  const pending = policy ? pendingValues(policy).length : 0;
  const legacy = policy?.exception != null && policy.exception.allowed_values === null;
  // A value in the table below isn't listed again with the violations.
  const refused = policy ? policy.violations.filter((v) => v.state !== "pending") : [];
  const check = policy?.last_deploy_check;
  const run = policy?.compose_check;
  // The board's order: what can still be allowed, then allowed, then can't be.
  const rank = (f: UnreviewedFinding) => (f.grant ? 1 : f.key ? 0 : 2);
  const keys = [...(policy?.unreviewed ?? [])].sort((a, b) => rank(a) - rank(b));

  return (
    <div className="flex flex-col gap-3 text-[13px]">
      {isLoading && <p className="text-muted">Checking…</p>}
      {isError && (
        <p role="alert" className="text-status-failed-fg">
          Could not load the deploy policy status.
        </p>
      )}
      {policy && (
        <>
          <div className="flex flex-col gap-2">
            <p className="leading-5 text-fg">
              Mode <span className="font-mono">{policy.mode}</span>:{" "}
              {policy.mode === "warn"
                ? "violations are logged and the deploy goes ahead."
                : "a violation refuses the deploy."}{" "}
              {policy.exception ? (
                <>
                  Host-access exception for{" "}
                  <span className="font-mono">
                    {policy.exception.allowed_rules.join(", ")}
                  </span>
                  , granted by{" "}
                  {policy.exception.granted_by_name ||
                    policy.exception.granted_by_email ||
                    "an operator"}{" "}
                  on{" "}
                  <span className="font-mono">
                    {policy.exception.updated_at.slice(0, 10)}
                  </span>
                  : {policy.exception.reason}
                </>
              ) : (
                "No host-access exception granted."
              )}
            </p>
            <p className="text-xs leading-[18px] text-muted">
              A host-access exception covers the older rules: privileged, host
              mounts, capabilities, devices and the like.
              {compose &&
                " A compose key outside the defaults is allowed for the project on its own row below."}
            </p>
            {policy.compose_checked_at_deploy && (
              <p className="flex items-start gap-2 leading-5 text-fg/85">
                <GitCommitHorizontal
                  className="mt-0.5 h-[15px] w-[15px] flex-none text-muted"
                  aria-hidden="true"
                />
                <span>
                  {check && (
                    <>
                      {check.source === "check"
                        ? `Checked now by ${check.checked_by_name || "a deleted account"}`
                        : "Deployed"}{" "}
                      at{" "}
                      <span className="font-mono text-xs">
                        {check.commit_sha.slice(0, 7) || "an unknown commit"}
                      </span>{" "}
                      · {ago(check.checked_at, now)}.{" "}
                    </>
                  )}
                  Each deploy and Check now reads the compose file from the
                  repository.
                </span>
              </p>
            )}
          </div>

          {run?.state === "checking" && (
            <Strip tone="building" icon={<Loader2 className="motion-safe:animate-spin" />}>
              <b className="font-semibold">Checking the branch at its head.</b>{" "}
              Started {ago(run.started_at, now)}.{" "}
              {keys.length > 0
                ? "The findings below are from the check before; this card updates when it ends."
                : "This card updates when it ends."}
            </Strip>
          )}
          {run?.state === "failed" && (
            <Strip tone="failed" icon={<CircleX />}>
              <b className="font-semibold">
                Check now failed {ago(run.started_at, now)}.
              </b>{" "}
              {run.error} Nothing was recorded
              {check
                ? `: the findings below are from the check ${ago(check.checked_at, now)}`
                : ""}
              .
            </Strip>
          )}
          {run?.state === "refused" && (
            <Strip tone="failed" icon={<CircleX />}>
              <b className="font-semibold">Check now refused the compose file.</b>{" "}
              A deploy of it is refused in either mode
              {run.violations.length > 0 ? ":" : `: ${run.error}`}
              {run.violations.length > 0 && (
                <ul className="mt-2 flex flex-col gap-1 rounded-md border border-subtle bg-ground px-2.5 py-1.5 font-mono text-xs">
                  {run.violations.map((v, i) => (
                    <li key={`${v.field}-${i}`} className="break-all">
                      {v.field}: {v.message}
                    </li>
                  ))}
                </ul>
              )}
            </Strip>
          )}
          {policy.not_checked && !run && (
            <Strip tone="pending" icon={<AlertTriangle />}>
              {policy.compose_checked_at_deploy ? (
                <>
                  <b className="font-semibold">Not checked since the upgrade.</b>{" "}
                  {name}&apos;s compose file comes from its repository, which
                  Toft reads only when it deploys or checks. This release
                  hasn&apos;t read it yet, so it can&apos;t say whether the
                  next release would refuse it. Check now fetches the branch at
                  its head and checks it on the panel: nothing is built,
                  deployed or started.
                </>
              ) : (
                <>
                  <b className="font-semibold">Not checked yet.</b> Toft
                  checks a compose file stored in Toft when the panel starts,
                  and each time it or its variables are saved.
                </>
              )}
            </Strip>
          )}

          {pending > 0 && policy.exception && (
            <p
              role="status"
              className="flex items-start gap-2 rounded-lg border border-status-pending/40 bg-status-pending-soft px-3 py-2.5 leading-5 text-fg"
            >
              <AlertTriangle
                className="mt-0.5 h-[15px] w-[15px] flex-none text-status-pending-fg"
                aria-hidden="true"
              />
              <span>
                {pending === 1 ? "One value" : `${pending} values`} changed after
                the exception was approved on{" "}
                <span className="font-mono text-xs">
                  {policy.exception.updated_at.slice(0, 10)}
                </span>
                . Deploys of {name}{" "}
                {policy.mode === "warn" ? "would be refused in enforce mode" : "are refused"}{" "}
                until an instance operator approves it.
              </span>
            </p>
          )}
          {legacy && (
            <p className="rounded-lg border border-subtle px-3 py-2.5 leading-5 text-fg/85">
              Covers any value: granted before v0.25.0. Grant it again to pin it
              to today&apos;s values, so a changed path, image or command needs
              an operator again.
            </p>
          )}
          {!legacy && current.length > 0 && (
            <div className="flex flex-col gap-2">
              <h3 className="text-[13px] font-semibold text-fg">
                Values for the allowed rules
              </h3>
              <div role="group" tabIndex={0} aria-label="Values for the allowed rules" className="overflow-x-auto rounded-lg border border-subtle">
                <table className="w-full min-w-[640px] border-collapse">
                  <thead>
                    <tr className="text-left text-xs text-muted">
                      {["State", "Rule", "Value", "Runs"].map((h) => (
                        <th
                          key={h}
                          scope="col"
                          className="border-b border-subtle px-3 py-2 font-medium"
                        >
                          {h}
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((v, i) => (
                      <tr key={`${v.rule}-${v.field}-${v.value}-${v.image}-${i}`}>
                        <td className="whitespace-nowrap border-t border-subtle px-3 py-2">
                          {v.state === "pinned" ? (
                            <span className="inline-flex items-center gap-1.5 text-status-running-fg">
                              <Check className="h-[13px] w-[13px]" aria-hidden="true" />
                              Approved
                            </span>
                          ) : v.state === "pending" ? (
                            <span className="inline-flex items-center gap-1.5 text-status-pending-fg">
                              <AlertTriangle className="h-[13px] w-[13px]" aria-hidden="true" />
                              Not approved
                            </span>
                          ) : (
                            <span className="text-muted">Approved, not used now</span>
                          )}
                        </td>
                        <td className="border-t border-subtle px-3 py-2 font-mono text-xs text-fg">
                          {v.rule}
                        </td>
                        <td className="border-t border-subtle px-3 py-2">
                          <span className="flex flex-col">
                            <span className="whitespace-pre-wrap break-all font-mono text-xs text-fg">
                              {v.value}
                            </span>
                            <span className="text-xs text-muted">{v.field}</span>
                          </span>
                        </td>
                        <td className="break-all border-t border-subtle px-3 py-2 font-mono text-xs text-fg/85">
                          {runs(v)}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              <p className="text-xs leading-[17px] text-muted">
                A deploy with another value for these rules, another image or
                another repository is refused until an operator approves it.
                Saving it is not.
              </p>
            </div>
          )}

          {policy.control_plane_restricted && (
            <p className="rounded-lg border border-subtle bg-raised/50 px-3 py-2.5 leading-5 text-fg/85">
              {name} has no server of its own, so it deploys to the
              control-plane server. Until app networks are isolated, only
              instance operators can deploy it there, and git-push deploys are
              refused. An operator can allow it with the{" "}
              <span className="font-mono">control_plane</span> exception.
            </p>
          )}
          <PolicyViolationList
            violations={refused}
            tone={policy.mode === "warn" ? "warning" : "refused"}
            title={
              policy.mode === "warn"
                ? "Would be refused in enforce mode"
                : "The next deploy will be refused"
            }
          />
          {policy.exception && (
            <PolicyViolationList
              violations={policy.allowed.filter((v) => v.state !== "pinned")}
              tone="allowed"
              title="Allowed by the exception"
            />
          )}
          {policy.invalid_env_keys.length > 0 && (
            <p className="text-status-pending-fg">
              Variable names to fix (letters, digits and _ only, not starting
              with a digit):{" "}
              <span className="font-mono">
                {policy.invalid_env_keys.join(", ")}
              </span>
            </p>
          )}
          {keys.length > 0 && (
            <section
              aria-labelledby={`keys-${serviceId}`}
              className="-mx-4 -mb-4 mt-1 border-t border-subtle"
            >
              <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 px-4 pb-1 pt-3">
                <h3 id={`keys-${serviceId}`} className="text-[13px] font-semibold text-fg">
                  Compose keys outside the defaults
                </h3>
                <span className="text-xs text-muted">
                  {(run?.state === "checking" || run?.state === "failed") && check
                    ? `From the check ${ago(check.checked_at, now)}`
                    : notAllowed(policy).length === 0
                      ? `Every key here is allowed for ${projectName}`
                      : policy.mode === "warn"
                        ? "Not reviewed: warn mode logs these, it won’t refuse them"
                        : "Refused from the next release unless allowed"}
                </span>
              </div>
              <ul>
                {keys.map((f, i) => (
                  <KeyRow
                    key={`${f.field}-${i}`}
                    finding={f}
                    first={i === 0}
                    mode={policy.mode}
                    name={name}
                    projectId={projectId}
                    projectName={projectName}
                    canAllow={policy.can_manage_exceptions}
                    onAllow={() => setAllowing(f)}
                  />
                ))}
              </ul>
            </section>
          )}
        </>
      )}

      {policy?.can_manage_exceptions && allowing && (
        <AllowKeyDialog
          finding={allowing}
          onClose={() => setAllowing(null)}
          serviceId={serviceId}
          name={name}
          projectId={projectId}
          projectName={projectName}
          check={check ?? null}
          mode={policy.mode}
        />
      )}
    </div>
  );
}

/** A full-width notice in the card: a check running, failed or refused, or
 *  a stack not checked yet. */
function Strip({
  tone,
  icon,
  children,
}: {
  tone: "building" | "failed" | "pending";
  icon: React.ReactElement<{ className?: string }>;
  children: React.ReactNode;
}) {
  return (
    <div
      role="status"
      className={cn(
        "-mx-4 flex items-start gap-2.5 border-y border-subtle px-4 py-3 leading-5 text-fg",
        tone === "building" && "bg-status-building-soft",
        tone === "failed" && "bg-status-failed-soft",
        tone === "pending" && "bg-status-pending-soft",
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          "mt-0.5 flex-none [&>svg]:h-[15px] [&>svg]:w-[15px]",
          tone === "building" && "text-status-building-fg",
          tone === "failed" && "text-status-failed-fg",
          tone === "pending" && "text-status-pending-fg",
        )}
      >
        {icon}
      </span>
      <div className="min-w-0 flex-1">{children}</div>
    </div>
  );
}

/** One compose key outside the defaults: allowed for the project, refused
 *  (or, in warn mode, logged) unless allowed, or one no operator can allow. */
function KeyRow({
  finding: f,
  first,
  mode,
  name,
  projectId,
  projectName,
  canAllow,
  onAllow,
}: {
  finding: UnreviewedFinding;
  first: boolean;
  mode: string;
  name: string;
  projectId: string;
  projectName: string;
  canAllow: boolean;
  onAllow: () => void;
}) {
  const g = f.grant;
  const allowable = !g && !!f.key;
  return (
    <li
      className={cn(
        "flex flex-wrap items-start gap-x-3 gap-y-2 px-4 py-3",
        !first && "border-t border-subtle",
      )}
    >
      {g ? (
        <CircleCheck className="mt-0.5 h-[15px] w-[15px] flex-none text-status-running-fg" aria-hidden="true" />
      ) : (
        <AlertTriangle className="mt-0.5 h-[15px] w-[15px] flex-none text-status-pending-fg" aria-hidden="true" />
      )}
      <div className="flex min-w-0 flex-1 flex-col gap-1.5 sm:basis-[320px]">
        <p className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <code className="rounded border border-subtle bg-raised px-1.5 py-0.5 font-mono text-xs text-fg">
            {shortKey(f)}
          </code>
          {f.service && (
            <span className="text-muted">
              in <span className="font-mono text-xs text-fg">services.{f.service}</span>
            </span>
          )}
          <span
            className={cn(
              "text-xs font-medium",
              g ? "text-status-running-fg" : "text-status-pending-fg",
            )}
          >
            {g
              ? `Allowed for ${projectName}`
              : !f.key
                ? "Can’t be allowed"
                : mode === "warn"
                  ? "Not reviewed: logged, not refused"
                  : "Refused from the next release"}
          </span>
        </p>
        {f.value && (
          <code className="w-fit max-w-full whitespace-pre-wrap break-all rounded border border-subtle bg-ground px-2 py-1 font-mono text-xs text-fg">
            {f.value}
          </code>
        )}
        <p className="leading-5 text-fg/85">
          {g
            ? `Allowed for ${projectName} at this value by ${g.granted_by_name || g.granted_by_email || "a deleted account"} on ${g.created_at.slice(0, 10)}: “${g.reason}”`
            : f.message}
        </p>
        {allowable && !canAllow && (
          <p className="text-xs leading-[18px] text-muted">
            An instance operator can allow it for {projectName} at this
            value. Or remove the key from {name}&apos;s compose file.
          </p>
        )}
      </div>
      {(g || (allowable && canAllow)) && (
      <div className="max-sm:w-full max-sm:pl-[27px]">
      {g ? (
        <Link
          href={`/projects/${projectId}/settings#s-compose`}
          className="text-[13px] text-link hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-focus"
        >
          Project settings
        </Link>
      ) : (
        allowable &&
        canAllow && (
          <Button variant="outline" size="sm" onClick={onAllow} className="h-auto min-h-8 whitespace-normal py-1.5 [overflow-wrap:anywhere] max-sm:w-full">
            Allow for {projectName}…
          </Button>
        )
      )}
      </div>
      )}
    </li>
  );
}

/** Allows the project the value a service has at a compose key (an instance
 *  operator, with the password confirmed). */
function AllowKeyDialog({
  finding: f,
  onClose,
  serviceId,
  name,
  projectId,
  projectName,
  check,
  mode,
}: {
  finding: UnreviewedFinding;
  onClose: () => void;
  serviceId: string;
  name: string;
  projectId: string;
  projectName: string;
  check: ServiceDeployPolicy["last_deploy_check"];
  mode: string;
}) {
  const queryClient = useQueryClient();
  const reauth = useReauth();
  const [reason, setReason] = useState("");
  const key = shortKey(f);
  const allow = useMutation({
    mutationFn: async () => {
      if (!(await reauth(ALLOW_KEY_WHY))) throw new Cancelled();
      return deployPolicyService.grantKey(projectId, {
        service_id: serviceId,
        field: f.field,
        value: f.value ?? "",
        reason: reason.trim(),
      });
    },
    onSuccess: () => {
      toast.success(`${key} allowed for ${projectName}`);
      queryClient.invalidateQueries({ queryKey: deployPolicyQueryKey(serviceId) });
      queryClient.invalidateQueries({ queryKey: composeKeyGrantsQueryKey(projectId) });
      onClose();
    },
    onError: (err: Error) => {
      if (err instanceof Cancelled) return;
      toast.error(err.message || `Couldn’t allow ${key}`);
      // values_changed: the card reads the value again.
      if (err instanceof ApiError && err.status === 409)
        queryClient.invalidateQueries({ queryKey: deployPolicyQueryKey(serviceId) });
    },
  });
  return (
    <Dialog open onOpenChange={(o) => !o && !allow.isPending && onClose()}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>
            Allow {key} for {projectName}
          </DialogTitle>
          <DialogDescription>
            Every service of {projectName} whose{" "}
            <span className="font-mono">{key}</span> is exactly this value
            deploys without this finding, previews included. Any other value
            {mode === "warn" ? " is logged again" : " is refused from the next release"}{" "}
            until an operator allows it.
          </DialogDescription>
        </DialogHeader>
        <dl className="overflow-hidden rounded-lg border border-subtle text-[13px]">
          {(
            [
              [
                "Value",
                <code key="v" className="block w-fit max-w-full whitespace-pre-wrap break-all rounded border border-subtle bg-ground px-1.5 py-0.5 font-mono text-xs text-fg">
                  {f.value}
                </code>,
              ],
              [
                "Found in",
                check
                  ? `${name}, at ${check.commit_sha.slice(0, 7) || "an unknown commit"}, checked ${formatDateTime(check.checked_at)}`
                  : `${name}'s compose file, stored in Toft`,
              ],
              ["What it does", f.message],
            ] as const
          ).map(([k, v], i) => (
            <div
              key={k}
              className={cn("grid grid-cols-[110px_1fr] gap-3 px-3 py-2.5", i > 0 && "border-t border-subtle")}
            >
              <dt className="text-muted">{k}</dt>
              <dd className="min-w-0 text-fg">{v}</dd>
            </div>
          ))}
        </dl>
        <div className="mt-2 flex flex-col gap-1.5">
          <label htmlFor="allow-key-reason" className="text-[13px] font-medium text-fg">
            Reason
          </label>
          <Textarea
            id="allow-key-reason"
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            maxLength={1000}
            disabled={allow.isPending}
            required
            rows={3}
            aria-describedby="allow-key-reason-help"
          />
          <p id="allow-key-reason-help" className="text-xs text-muted">
            Required. It is kept with the grant and shown wherever the grant is.
          </p>
        </div>
        <p className="flex items-start gap-2 rounded-lg border border-subtle px-3 py-2.5 text-xs leading-[18px] text-muted">
          <Info className="mt-0.5 h-3.5 w-3.5 flex-none" aria-hidden="true" />
          Goes to the audit log with your reason. Toft asks for your password
          next. Revoke it from {projectName}&apos;s settings.
        </p>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose} disabled={allow.isPending}>
            Cancel
          </Button>
          <Button onClick={() => allow.mutate()} disabled={allow.isPending || !reason.trim()} className="h-auto min-h-8 whitespace-normal py-1.5 [overflow-wrap:anywhere]">
            {allow.isPending ? "Allowing…" : `Allow for ${projectName}…`}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/**
 * The Deploy policy card's head: Check now for a compose file from a
 * repository (owners, developers and instance operators), and the
 * host-access exception for instance operators.
 */
export function DeployPolicyActions({
  serviceId,
  name,
  canCheck,
}: {
  serviceId: string;
  name: string;
  /** An owner or developer of the service's workspace. */
  canCheck: boolean;
}) {
  const queryClient = useQueryClient();
  const [dialogOpen, setDialogOpen] = useState(false);
  const { data: policy } = useQuery({
    ...deployPolicyQuery(serviceId),
    meta: { quietFailure: "the card's body reads the same query and says it failed" },
  });
  const checkNow = useMutation({
    mutationFn: () => deployPolicyService.checkCompose(serviceId),
    onSettled: () =>
      queryClient.invalidateQueries({ queryKey: deployPolicyQueryKey(serviceId) }),
    onError: (err: Error) => {
      // check_running: the card follows the one running.
      if (err instanceof ApiError && (err.body as { data?: { code?: string } } | null)?.data?.code === "check_running") return;
      toast.error(err.message || "Couldn’t start the check");
    },
  });
  if (!policy) return null;
  const run = policy.compose_check?.state;
  const checking = run === "checking" || checkNow.isPending;
  const legacy = policy.exception != null && policy.exception.allowed_values === null;
  const pending = pendingValues(policy).length;
  return (
    <div className="flex flex-wrap items-center gap-2">
      {policy.compose_checked_at_deploy && (canCheck || policy.can_manage_exceptions) && (
        <Button
          variant={policy.not_checked && !run ? "default" : "outline"}
          size="sm"
          disabled={checking}
          onClick={() => checkNow.mutate()}
        >
          {checking ? (
            <Loader2 className="h-3.5 w-3.5 motion-safe:animate-spin" aria-hidden="true" />
          ) : (
            <RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />
          )}
          {checking ? "Checking…" : run ? "Check again" : "Check now"}
        </Button>
      )}
      {policy.can_manage_exceptions && (
        <Button variant="outline" size="sm" onClick={() => setDialogOpen(true)}>
          {!policy.exception
            ? "Host-access exception…"
            : legacy
              ? "Grant it again…"
              : pending > 0
                ? "Approve the changed value…"
                : "Change or revoke the exception…"}
        </Button>
      )}
      {policy.can_manage_exceptions && (
        <ExceptionDialog
          key={String(dialogOpen)}
          open={dialogOpen}
          onOpenChange={setDialogOpen}
          serviceId={serviceId}
          name={name}
          policy={policy}
        />
      )}
    </div>
  );
}

/** The password prompt was dismissed: nothing to report. */
class Cancelled extends Error {}

function ExceptionDialog({
  open,
  onOpenChange,
  serviceId,
  name,
  policy,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  serviceId: string;
  name: string;
  policy: ServiceDeployPolicy;
}) {
  const queryClient = useQueryClient();
  // Granting and revoking need the operator's password confirmed (D-53).
  const reauth = useReauth();
  const grantable = policy.rules.filter((r) => r.grantable);
  // The current exception's rules, or else the rules the saved
  // configuration breaks.
  const [selected, setSelected] = useState<Set<string>>(() => {
    if (policy.exception) return new Set(policy.exception.allowed_rules);
    return new Set(
      policy.violations
        .map((v) => v.rule)
        .filter((r) => grantable.some((g) => g.rule === r)),
    );
  });
  const [reason, setReason] = useState(policy.exception?.reason ?? "");
  // The read the rules were chosen on: a grant sends its version, and a new
  // read keeps what was changed since it.
  const [read, setRead] = useState(policy);
  const [conflict, setConflict] = useState(false);
  const readAgain = async () => {
    const fresh = await queryClient
      .fetchQuery({ ...deployPolicyQuery(serviceId), staleTime: 0 })
      .catch(() => null);
    if (!fresh) {
      toast.error("Couldn’t read the exception. Try again.");
      return;
    }
    const before = read.exception?.allowed_rules ?? [];
    const added = [...selected].filter((r) => !before.includes(r));
    const removed = before.filter((r) => !selected.has(r));
    setSelected(
      new Set([
        ...(fresh.exception?.allowed_rules ?? []).filter((r) => !removed.includes(r)),
        ...added,
      ]),
    );
    setRead(fresh);
    setConflict(false);
  };

  const done = (message: string) => {
    toast.success(message);
    queryClient.invalidateQueries({
      queryKey: deployPolicyQueryKey(serviceId),
    });
    onOpenChange(false);
  };
  const grant = useMutation({
    mutationFn: async () => {
      if (!(await reauth(GRANT_EXCEPTION_WHY))) throw new Cancelled();
      return deployPolicyService.grantException(
        serviceId,
        Array.from(selected),
        reason.trim(),
        policy.values_digest,
        read.version,
      );
    },
    onSuccess: () => done("Exception saved and recorded in the audit log"),
    onError: (err: Error) => {
      if (err instanceof Cancelled) return;
      if (changedSinceRead(err)) {
        setConflict(true);
        return;
      }
      toast.error(err.message ?? "Failed to grant the exception");
      // values_changed: reload, so the dialog lists the values to approve.
      if (err instanceof ApiError && err.status === 409)
        queryClient.invalidateQueries({ queryKey: deployPolicyQueryKey(serviceId) });
    },
  });
  const revoke = useMutation({
    mutationFn: async () => {
      if (!(await reauth(REVOKE_EXCEPTION_WHY))) throw new Cancelled();
      return deployPolicyService.revokeException(serviceId, reason.trim());
    },
    onSuccess: () => done("Exception revoked"),
    onError: (err: Error) => {
      if (!(err instanceof Cancelled))
        toast.error(err.message ?? "Failed to revoke the exception");
    },
  });
  const busy = grant.isPending || revoke.isPending;
  // What granting pins (D-124), as the server will: the current values of
  // the selected rules. control_plane and net_raw have none.
  const fromRepo = policy.compose_checked_at_deploy;
  const seen = new Set<string>();
  const values = allViolations(policy).filter((v) => {
    const key = `${v.rule}\u0000${v.service}\u0000${v.value}\u0000${v.image}`;
    if (!v.value || !selected.has(v.rule) || seen.has(key)) return false;
    seen.add(key);
    return true;
  });
  const check = policy.last_deploy_check;
  const toggle = (rule: string) =>
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(rule)) next.delete(rule);
      else next.add(rule);
      return next;
    });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>Deploy policy exception for {name}</DialogTitle>
          <DialogDescription>
            Rules you allow stop blocking {name}&apos;s deploys. Each one gives
            it more power over the server it runs on, so allow only what it
            needs. Reserved labels, files outside the project and the other
            integrity rules can never be allowed.
          </DialogDescription>
        </DialogHeader>
        <fieldset className="flex flex-col">
          <legend className="mb-2 text-[13px] font-medium text-fg">
            Allowed rules · {selected.size} of {grantable.length} selected
          </legend>
          <div className="max-h-72 overflow-y-auto rounded-lg border border-subtle">
            {grantable.map((r, i) => (
              <label
                key={r.rule}
                className={cn(
                  "flex cursor-pointer items-start gap-2.5 px-3 py-2 text-[13px]",
                  i > 0 && "border-t border-subtle",
                  selected.has(r.rule) && "bg-accent-soft",
                )}
              >
                <input
                  type="checkbox"
                  className="mt-0.5 h-4 w-4 accent-[var(--link)]"
                  checked={selected.has(r.rule)}
                  onChange={() => toggle(r.rule)}
                  disabled={busy}
                />
                <span className="flex flex-col">
                  <span className="font-mono text-xs text-fg">{r.rule}</span>
                  <span className="text-xs text-muted">{r.description}</span>
                </span>
              </label>
            ))}
          </div>
        </fieldset>
        <div className="mt-1.5 flex flex-col gap-1.5">
          <span className="text-[13px] font-medium text-fg">
            Values it approves
          </span>
          <span className="text-xs leading-[17px] text-muted">
            {fromRepo
              ? check
                ? `${name}'s compose file is read from the repository at deploy, so these are what its last deploy found (${check.commit_sha.slice(0, 7) || "unknown commit"}, ${formatDateTime(check.checked_at)}).`
                : `${name}'s compose file is read from the repository at deploy, and it hasn't deployed since v0.25.0. Deploy it once, then approve what the deploy found.`
              : `${name}'s saved settings now, for the rules you allow. A deploy with another value, image or repository is refused until an operator approves it again.`}
            {policy.exception?.allowed_values?.length
              ? " Values approved before stay approved while you allow their rule."
              : ""}
          </span>
          {values.length > 0 ? (
            <ul tabIndex={0} aria-label="Values it approves" className="flex max-h-48 flex-col overflow-y-auto rounded-lg border border-subtle">
              {values.map((v, i) => (
                <li
                  key={`${v.rule}-${v.field}-${v.value}-${i}`}
                  className={cn(
                    "flex flex-wrap gap-x-3 gap-y-0.5 px-3 py-2.5 text-[13px]",
                    i > 0 && "border-t border-subtle",
                  )}
                >
                  <span className="flex-[0_0_130px] font-mono text-xs text-fg/70">
                    {v.rule}
                  </span>
                  <span className="flex min-w-0 flex-[1_1_260px] flex-col">
                    <span className="whitespace-pre-wrap break-all font-mono text-xs text-fg">
                      {v.value}
                    </span>
                    <span className="text-xs text-muted">{runs(v)}</span>
                  </span>
                </li>
              ))}
            </ul>
          ) : (
            <span className="rounded-lg border border-subtle px-3 py-2 text-xs text-muted">
              None for the rules selected.
            </span>
          )}
        </div>
        <div className="mt-1.5 flex flex-col gap-1.5">
          <label
            htmlFor="exception-reason"
            className="text-[13px] font-medium text-fg"
          >
            Reason, written to the audit log
          </label>
          <Textarea
            id="exception-reason"
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            maxLength={1000}
            disabled={busy}
            rows={2}
          />
          <p className="text-xs text-muted">
            For example: monitoring reads container stats from the Docker
            socket.
          </p>
        </div>
        {conflict && (
          <div role="alert" className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 rounded-lg bg-status-failed-soft px-3 py-2.5 text-[13px] text-status-failed-fg">
            <p className="min-w-0 flex-[1_1_320px]">
              This exception changed since you opened it, so nothing was saved. What you chose is still here.
            </p>
            <Button type="button" variant="outline" size="sm" onClick={() => void readAgain()}>
              Read it again
            </Button>
          </div>
        )}
        <DialogFooter className="flex-wrap">
          {policy.exception && (
            <Button
              variant="destructive"
              onClick={() => revoke.mutate()}
              disabled={busy}
              className="mr-auto"
            >
              {revoke.isPending ? "Revoking…" : "Revoke exception"}
            </Button>
          )}
          <Button
            variant="outline"
            onClick={() => onOpenChange(false)}
            disabled={busy}
          >
            Cancel
          </Button>
          <Button
            onClick={() => grant.mutate()}
            disabled={busy || conflict || selected.size === 0 || !reason.trim()}
          >
            {grant.isPending
              ? "Saving…"
              : policy.exception
                ? "Update exception"
                : "Grant exception"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
