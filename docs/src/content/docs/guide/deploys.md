---
title: Deploys
description: How projects, environments and services fit together, and what happens when you deploy one.
sidebar:
  order: 2
---

A deploy builds or pulls a service's image, starts it on its server and moves
traffic to it. This page covers where services live, the three sources a
service deploys from, and what Toft checks before, during and after a deploy.

## Projects, environments and services

Everything sits in a hierarchy:

```
workspace → project → environment → service
```

- A **workspace** holds your team, your servers and the agent policy.
- A **project** is one product, such as Northwind's storefront. It holds the
  project's repositories, issues and docs as well as its services.
- An **environment** is one copy of the project: `production`, `staging`,
  `dev`. Each has its own network.
- A **service** is one deployable unit: a web app, a worker, a database.

A service can also be shared by the whole project, or by the whole workspace,
instead of belonging to one environment.

An environment named `production` or `prod` is created **protected**. Deploying,
stopping, restarting or deleting anything in a protected environment, or
replacing one of its secrets, asks you to confirm first. You can turn
protection on or off for any environment.

## Sources

A service deploys from one of three sources. You choose it when you create
the service.

| Source | What Toft does |
| --- | --- |
| Git | Clones the branch and builds an image on the server, then runs it. |
| Docker image | Pulls the image and runs it. A private registry's login goes in Settings → Credentials. |
| Compose | Runs `docker compose up` with a file kept in the panel or in a repository. |

### Git

A git service builds from one of the project's own repositories in Toft, or
from any repository URL. For a private repository at a URL, store a username
and token in Settings → Credentials. For a private base image in the
Dockerfile's `FROM`, store that registry's login there too.

Settings → Source offers two builders:

- **Dockerfile**: builds `Dockerfile` in the base directory (the repository
  root when the base directory is empty). The build context is always the
  repository root, so a Dockerfile in a monorepo package can copy files from
  the root. It holds the commit's files without `.git`, so a build can't run
  `git`, and redeploying the same commit builds from Docker's cache.
- **Nixpacks**: detects the language and builds it. You can replace the
  install, build and start commands it detects. Toft brings Nixpacks for the
  panel's own server, where it runs in a sandbox: an unprivileged user with
  an empty environment, seeing the build's own files and none of the
  server's (the network stays reachable). On a server you add, Nixpacks
  must be installed.
  There it runs in a sandbox that sees the build's own files and nothing
  else of the server, when the server is added with a root login and its
  Nixpacks is the static build (the `musl` release, which Nixpacks' install
  script fetches); otherwise it runs as the server's login and the deploy
  log says so. A link in the repository that leads out of it fails a
  Nixpacks build on any server, and so does a `nixpacks.toml` whose static
  assets or `nixpkgsArchive` name a path outside Nixpacks' own folder.

Builds run on a BuildKit container Toft keeps on each server, on a network
of its own: a build reaches the internet, and no private address until an
instance operator lists it
([What a build can reach](/toft/guide/servers/#what-a-build-can-reach)).
Until 1.2.3 builds ran on Docker's built-in BuildKit, whose downloads left
from the server's own network. A service's isolation level (Sandboxed, or
Sandboxed with a strict network) is about its running containers; it never
covered its build.

Each service's builds are kept apart from every other service's on the
server:

- A `RUN --mount=type=cache` cache belongs to the service. Its next build
  finds it; no other service's build can read it or write to it.
- Every build uses the Dockerfile syntax Toft ships with (`docker/dockerfile:1`,
  pinned). A `# syntax=` line in a Dockerfile is not followed.
- A build has no secrets: `--mount=type=secret` and `--mount=type=ssh` get
  nothing, and `--network=host` is refused.
- A build pulls its base images with the service's own registry login, or
  with none: a `docker login` someone ran on the server is never used. The
  login goes only to its registry, and no `RUN` step can read it.
- A base image comes from a registry. A `FROM` that names an image existing
  only in the server's Docker (built or loaded there, never pushed) fails
  with `pull access denied`.

The first two also hold for the images a Compose stack builds.

Only variables with a public framework prefix (`NEXT_PUBLIC_`, `VITE_`,
`REACT_APP_`, `NG_APP_`) are passed to the build as build arguments, since
their values end up in the browser bundle anyway. Everything else, secrets
included, reaches the container only when it starts, so it never sits in an
image layer. A build from a Toft repository also gets `TOFT_GIT_SHA` and
`TOFT_GIT_BRANCH`.

**Deploy on push** is on by default. A push to the service's branch deploys
it:

- From a Toft repository, nothing else is needed.
- From GitHub, add the project's webhook to each repository. Open the
  project's Settings, find **Deploy on push from GitHub**, and copy the URL and
  secret into the repository's webhook settings in GitHub. Set the content
  type to `application/json` and send only push events.

Turn Deploy on push off and the service deploys only when someone deploys it.

### Docker image

An image service runs the image you name, with an optional start command. A
deploy can name a different tag, for example from CI with
`toft deploy <service> --image 1.2.3` (see the [CLI reference](/toft/reference/cli/)).

### Compose

A Compose service runs a whole stack. The file is either written in the
panel or read from a repository at a path you choose. Domains go to one of
the stack's services: Settings → Domain routing picks which one, and on which
port. With a single service in the file, that service is chosen for you.

The service's variables reach the file as `${NAME}`. Toft adds `TOFT_URL`,
the service's address (`https://` and its first domain), so an app can be
told where it lives; a `TOFT_URL` of your own wins. The catalog's apps
(Uptime Kuma, Plausible, n8n, Ghost, Umami) are Compose services made this
way, and you can edit their file like any other.

No catalog entry starts with a default login. Its passwords are generated
at creation and saved as secrets, shown once. Umami's admin account gets
its generated password at the first start. Uptime Kuma, Plausible, n8n and
Ghost make whoever opens them first their admin, so they start behind a
temporary login (user `toft`): set up the app's admin account, then turn the
login off in Settings → Access.

A private registry's login in Settings → Credentials is used by that
service's deploy only, for the images it pulls and the base images it
builds from. A `docker login` someone ran on the server is used by no
deploy: a service that pulls a private image needs its own credentials.

A stack that builds its images is built on every deploy. Where one of its
services builds on another's image, name that image as a build context
(`additional_contexts: {base: "service:a"}` and `FROM base`): a plain `FROM`
of the other service's image isn't found, because it is in no registry.

Compose replaces containers in place, so a Compose deploy has no blue/green
switch.

## Health check and the switch

A single-container service deploys **blue/green** by default. The new
container starts next to the old one. Toft asks its health check, then runs
the post-deploy commands in it. Only then is the
old container retired. If any step fails, the new container is removed and the
old one keeps serving.

The health check is in Settings → Health check:

| Field | Default | Meaning |
| --- | --- | --- |
| Path | `/` | Asked with GET; a redirect passes. |
| Timeout per attempt | 5 seconds | 1 to 60. |
| Attempts | 5 for a web app, else 0 | 0 to 10, 2 seconds apart. 0 turns the check off. |
| Passes below | 500 | 500: an app that answers 404 is up. 400: a 404 fails too. |

The check is requested from inside the container's network, so the image
needs no `curl`. The app must listen on more than `127.0.0.1`. While the
service is live, the same path is checked every minute: a failure marks the
service unhealthy and raises an alert, without taking it offline.

:::tip
A web app built from git or an image checks `GET /` from its first deploy.
A worker, a database, a cache, a catalog add-on or a compose stack has no
check until you set Attempts; without one, Toft switches as soon as the new
container has started. A service created before Passes below existed
keeps its settings and passes below 400.
:::

A failed check names what it got, as in `GET / answered 503 on all 5
attempts`, and the deploy keeps the old container serving.

### Databases and caches deploy stop-then-start

Two database processes must never share one data directory. A database or
cache (Postgres, MySQL, MariaDB, MongoDB, Redis, Valkey) therefore deploys
**stop then start**: the old container stops before the new one starts, and
starts again if the new one fails. Before it counts as ready, the new
container must accept connections on its port and keep running for 10
seconds. Expect a few seconds of downtime per deploy.

Settings → Resources → Deploy strategy sets this per service:

| Choice | Behaviour |
| --- | --- |
| Automatic | Stop then start for a database or cache, zero downtime for anything else. The default. |
| Zero downtime | Always blue/green. |
| Stop then start | Always stop the old container first. |

What happens when a deploy is interrupted, by a server restart or a lost
connection, is in [Operating Toft](/toft/guide/operating/).

## Memory limits

Every deploy needs a memory limit, on every server. A new service gets the
default for its kind:

| Kind | Default limit |
| --- | --- |
| App | 512 MiB |
| Database | 1 GiB |
| Cache | 256 MiB |
| Admin tool | Its own, about twice its idle use: Adminer and Mailpit 64 MiB, phpMyAdmin 128 MiB, RedisInsight and MailHog 256 MiB, pgAdmin 512 MiB |

A Compose service needs a limit on each service in the stack, in the file or
in the panel. A deploy without one is refused, with a suggested value. The
panel measures each service's memory and suggests raising or lowering its
limit; you apply the suggestion. CPU limits stay optional. An instance
operator can grant an exception through the deploy policy (below).

When a deploy doesn't fit in its server's memory, Toft stops the server's
oldest [preview environments](/toft/guide/previews/) first to make room.

## Variables and secrets

A service reads two kinds of setting as environment variables:

- **Variables** are plain values you can read and edit. You can mask a
  service's variable so it shows as dots on screen; it stays readable.
- **Secrets** are encrypted and **write-once**: once saved, nobody can read
  them back, through the panel or the API. You can replace a secret's value
  or delete it.

Both can be set on a service or on an environment. An environment's
variables and secrets are shared with every service in it; where both set a
key, the service's own value wins. A plain variable can't reuse a key an
environment secret already has.

Changes take effect at the next deploy. Settings → Lifecycle hooks →
Required variables lists keys that must be set before a deploy runs.

## Deploy logs

Every deploy streams its log live: the build, the pull, each step of the
switch, and why it failed if it did. The panel follows it as it runs, and so
does `toft deploy --wait`. The running container's own output is under the
service's logs, which `toft logs --follow` also streams.

## Rollback

A rollback deploys an earlier deployment again. For a git or image service it
reuses that deployment's built image, so nothing is rebuilt. For a Compose
service it uses the image tag and repository commit that deployment ran with.
The service's current variables and secrets apply.

Roll back from the service's deployments in the panel, or with
`toft rollback <service>`, which picks the last successful deployment before
the newest. Viewers can't roll back.

## One deploy of a service at a time

A service's deploys run one after the other. A deploy asked for while another
of the same service is still running is accepted and waits its turn, whether
it comes from the panel, the CLI, a push or a rollback: it shows as pending,
and its log says it is waiting. Every push still gets a deploy of its own, in
the order they were accepted. The wait doesn't count toward the deploy's time
limit.

While a service is moving to another server, no other deploy of it is
accepted. Deploy it again once the move has finished.

## Deploy time limit

Every deploy has a time limit, 60 minutes by default. Set a service's own in
Settings → Resources → Deploy time limit, from 5 to 240 minutes; leave it
empty for the default. Time spent waiting for a build slot doesn't count.

A deploy still running at its limit fails, and its summary names the step it
was at. A single-container service keeps serving its previous version. A
Compose stack is left as far as it got, and the service shows as errored
until the next deploy.

## Deploy policy

The deploy policy decides what a service may mount, reach or change on its
server. It checks each save and each deploy, and refuses, for example:

- privileged containers, added capabilities and devices;
- host networking, and host PID, IPC or UTS namespaces;
- the Docker socket, and bind mounts of host paths;
- volumes that mount a host disk, a network share (nfs, cifs) or come from
  a volume plugin;
- log drivers that send a service's logs off the server (loki, syslog,
  gelf, fluentd, splunk), which the Docker daemon does from the server's
  own network;
- a build context, an additional context or a Dockerfile that the builder
  fetches from a URL (a git repository, a tarball), which is not the
  commit that was pushed;
- another stack's external volumes, or networks outside the service's
  environment;
- commands run on the server's host (Settings → Lifecycle hooks → Before
  deploy, on the host);
- a missing memory limit.

Settings → Deploy policy shows what a service's configuration violates and
why. Some rules can never be granted: labels and container names Toft
reserves, files outside the Compose file's directory, and environment
variables that steer Docker itself. For the others, an instance operator can
grant the service an exception, with their password and a reason. The
exception is pinned to the values it approved: change one of them and the
deploy is refused until an operator grants it again.

### Compose keys

Toft checks every key a Compose stack sets, at every depth, against the keys
it has reviewed. In 1.3 a key or value outside them is a warning in the
deploy log, and the service's Deploy policy card lists it under "Compose keys
outside the defaults"; from the next release it is refused. On an instance in
warn mode (`TOFT_DEPLOY_POLICY=warn`) it is logged and never refused.

Every key Compose accepts is reviewed and open, under the rules above, except
these.

**An instance operator allows them for a project, at one value** (**Allow** on
the card, with their password and a reason; a different value needs its own):

- top level: `models`;
- a service: `ports`, `models`, `dns`, `dns_opt`, `dns_search`,
  `extra_hosts`, `domainname`, `mac_address`, `links`, `external_links`,
  `oom_score_adj`, `storage_opt`, `blkio_config`, `cpu_rt_period`,
  `cpu_rt_runtime`, `pull_refresh_after`, `attach`, `develop`;
- a service's `build`: `provenance`, `sbom`;
- a service's `volumes` (long form): `bind.propagation`, `bind.selinux`,
  `bind.recursive`;
- a service's `networks.<name>`: `ipv4_address`, `ipv6_address`,
  `link_local_ips`, `mac_address`, `driver_opts`, `interface_name`,
  `gw_priority`;
- a service's `deploy`: `placement`, `update_config`, `rollback_config`,
  `endpoint_mode`, `mode`, `resources.reservations.generic_resources`;
- a network: `driver_opts`, `ipam`, `attachable`, `enable_ipv4`,
  `enable_ipv6`;
- a secret: `driver`, `driver_opts`, `template_driver`; a config:
  `template_driver`.

**Never allowed:** a service's `credential_spec` and `oom_kill_disable`; a
secret's `content`; a config's `driver` and `driver_opts`; a service's
`deploy.resources.limits.devices`, `deploy.resources.limits.generic_resources`
and `deploy.resources.reservations.pids`; `image` and `per_replica` in
`post_start` and `pre_stop`; and the Compose v1 leftovers `dockerfile`,
`log_driver`, `log_opt`, `net` and `volume_driver` on a service.

**Values.** These keys take only the values below; another value has no
allowance (it is reviewed and added to Toft):

| Key | Accepted |
| --- | --- |
| `pid`, `uts`, `userns_mode`, `cgroup` | unset, `private`, `service:<a service of this stack>` |
| `ipc` | the same, and `shareable` |
| `network_mode` | unset, `none`, `service:<a service of this stack>`; also `bridge` and `default` when the instance doesn't isolate apps' networks |
| a network's `driver` | unset, `bridge` |
| `build.cache_from`, `build.cache_to` | an image reference, `type=registry`, `type=inline` |
| `restart` | `"no"`, `always`, `on-failure`, `on-failure:<retries>`, `unless-stopped` |
| `pull_policy` | `always`, `never`, `missing`, `build`, `refresh`, `daily`, `weekly`, `every_<duration>` |
| `depends_on.<service>.condition` | `service_started`, `service_healthy`, `service_completed_successfully` |

`host` and `container:` in these keys, and a builder's network, stay under
the rules above.

A stack whose Compose file comes from a repository is read only when it
deploys. Until 1.3 has read it, it shows "not checked since the upgrade":
**Check now** on its card (or its row in Needs you) fetches the branch's head
as a deploy would and checks it, without building or deploying anything. A
deploy clears it too. Needs you lists the stacks the next release would refuse
and those not checked yet; **Instance → Deploy policy** has the instance's
report and the allowances per project.

How containers are isolated at runtime, including Sandboxed (gVisor), is in
the [isolation reference](/toft/reference/isolation/).
