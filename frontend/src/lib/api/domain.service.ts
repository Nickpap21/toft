import { fetchAPI } from "./client";
import type { components } from "./schema";

/** What adding a temporary (sslip.io) address to a service would do now. */
export type TemporaryAddress = components["schemas"]["TemporaryAddress"];
/** A temporary address just added, with the login Toft made for it, shown once. */
export type TemporaryCreated = components["schemas"]["DomainCreated"];
/** What stands in front of a service added with its temporary address. */
export type Protection = "login" | "caller_address";

export type DomainStatus = "pending" | "verified" | "failed";

export interface Domain {
    id: string;
    service_id: string;
    hostname: string;
    tls_enabled: boolean;
    status: DomainStatus;
    /** Who added it; "" when not recorded (before 0023). */
    created_by: string;
    /** The first deploy that routed it; null until then. */
    routed_at: string | null;
    /** When a valid certificate first answered for it; null until then (D-150). */
    certificate_at: string | null;
    /** Under sslip.io: for a first look (D-150). */
    temporary: boolean;
    /** The domain of the same service its visitors are sent to; null serves the app. */
    redirect_to: string | null;
    redirect_permanent: boolean;
    created_at: string;
    updated_at: string;
}

/** A domain on the workspace's Domains page (GET /domains, D-48). */
export interface WorkspaceDomain {
    id: string;
    hostname: string;
    created_at: string;
    /** "" when not recorded. */
    created_by: string;
    routed_at: string | null;
    certificate_at: string | null;
    temporary: boolean;
    redirect_to: string | null;
    redirect_permanent: boolean;
    service_id: string;
    service_name: string;
    scope: "environment" | "project" | "org";
    /** "" for a workspace service. */
    project_id: string;
    project_name: string;
    /** "" for a project or workspace service. */
    environment_name: string;
    /** "" is the panel host. */
    server_id: string;
}

export const domainService = {
    /** Every domain of the workspace's services. */
    listWorkspace: () => fetchAPI<WorkspaceDomain[]>(`/api/v1/domains`),

    list: (serviceId: string) =>
        fetchAPI<Domain[]>(`/api/v1/services/${serviceId}/domains`),

    /** Traefik serves every domain over HTTPS with a Let's Encrypt certificate. */
    create: (serviceId: string, hostname: string, redirect?: Redirect) =>
        fetchAPI<Domain>(`/api/v1/services/${serviceId}/domains`, {
            method: "POST",
            body: JSON.stringify({ hostname, tls_enabled: true, ...(redirect && { redirect_to: redirect.to, redirect_permanent: redirect.permanent }) }),
        }),

    temporary: (serviceId: string) =>
        fetchAPI<TemporaryAddress>(`/api/v1/services/${serviceId}/domains/temporary`),

    /** Adds the service's temporary address, behind protection when given: a
     *  login Toft makes comes back once, and caller_address allows only the
     *  address Toft sees the caller at. */
    createTemporary: (serviceId: string, protection?: Protection) =>
        fetchAPI<TemporaryCreated>(`/api/v1/services/${serviceId}/domains`, {
            method: "POST",
            body: JSON.stringify({ temporary: true, ...(protection && { protection }) }),
        }),

    /** Redirects the domain to another of the service's (to), or serves the app again (null). */
    setRedirect: (serviceId: string, domainId: string, to: string | null, permanent?: boolean) =>
        fetchAPI<Domain>(`/api/v1/services/${serviceId}/domains/${domainId}`, {
            method: "PATCH",
            body: JSON.stringify({ redirect_to: to, ...(to && { redirect_permanent: permanent }) }),
        }),

    /** DNS, certificate and routing of each domain, looked up now. */
    check: (serviceId: string) =>
        fetchAPI<DomainCheck>(`/api/v1/services/${serviceId}/domains/check`),

    delete: (serviceId: string, domainId: string) =>
        fetchAPI<void>(`/api/v1/services/${serviceId}/domains/${domainId}`, {
            method: "DELETE",
        }),
};

/** A redirect to the domain with this id. */
export interface Redirect {
    to: string;
    permanent: boolean;
}

export type DNSState = "here" | "elsewhere" | "none" | "unknown";
export type CertState = "valid" | "invalid" | "none" | "unknown";

export interface DomainCheck {
    checked_at: string;
    server: {
        name: string;
        /** Where the DNS must point; "" when not known. */
        address: string;
        wildcards_ok: boolean;
        /** The caller's workspace owns the server: the provider and provisioning are shown. */
        owner: boolean;
        dns_provider?: string;
        dns_provider_saved_at?: string;
        provisioned_at?: string;
    };
    /** A running container was read; otherwise nothing is routed. */
    routing_known: boolean;
    domains: {
        id: string;
        hostname: string;
        dns: DNSState;
        addresses: string[];
        certificate: CertState;
        not_after?: string;
        issuer?: string;
        routed: boolean;
        /** The hostname the live routes send it to; null when they serve it, or don't route it. */
        routed_redirect_to: string | null;
        /** What the server answers for a name that redirects and is routed. */
        redirect?: "ok" | "wrong" | "unknown";
        /** The HTTP status of that answer. */
        redirect_status?: number;
    }[];
    /** Still routed by the running container, no longer the service's. */
    routed_removed: string[];
}
