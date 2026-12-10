# 001 — 3proxy Kubernetes operator

## Scope

Build a Go operator in `github.com/abihf/3po` with two namespaced CRDs under `3proxy.labhf.dev/v1alpha1`. Use controller-runtime and checked-in manifests; no Helm chart, webhook, reload sidecar, SOCKS listener, raw 3proxy config, or public Service in v1.

| Resource | API and behavior |
| --- | --- |
| `ProxyServer` | `nserver` (explicit DNS resolver IPs), `port` (default `3128`), `logformat`, `nscache`, `maxconn`, `timezone` (UTC by default; optional fixed `±HH:MM` offset), and `allowedUserNamespaces` (namespace globs). Owns one Deployment, a ClusterIP Service, and runtime configuration Secrets in its namespace. Listens for HTTP forwarding and HTTPS CONNECT only. |
| `ProxyUser` | `serverRef.name`, `serverRef.namespace` (defaults to the user's namespace), `username`, `secretName`, and `allow` (an array of ACL objects). Owns a generated credential Secret in the user's namespace. Username, Secret name, and server reference are immutable; allow rules are editable. |

- Same-namespace users are allowed by default. Other namespaces must match at least one `allowedUserNamespaces` glob on `ProxyServer`. Match against the entire namespace name (`team-*`, or `*` for all namespaces) and reject malformed patterns. Every matching namespace is trusted to choose its own destinations through `ProxyUser`; `*` extends that trust to any namespace with `ProxyUser` write access. Removing a namespace's last match revokes its grants.
- Each `allow` object maps to one native `allow <username> * <targetlist> <targetportlist> <operationlist> <weekdayslist> <timeperiodslist>` line. Fields within a rule must all match; any matching rule allows access. An absent or empty `allow` array grants nothing. If a username conflicts on a server, exclude every conflicting user rather than silently picking one.
  - `targets` and `ports` are required non-empty lists. Targets support native DNS names, hostname wildmasks, IPs, CIDRs, and IP ranges, but not regex. Ports support individual ports and ranges. `["*"]` explicitly means any target or any port in its respective field.
  - `operations` limits native HTTP operations (for example `HTTP_GET` or `HTTP_CONNECT`). Omission allows HTTP forwarding and HTTPS CONNECT. Unsupported operations such as SOCKS `BIND` and `UDPASSOC` are rejected.
  - `weekdays` accepts day numbers and ranges (`0` or `7` is Sunday); `timePeriods` accepts `HH:MM:SS-HH:MM:SS` windows. Omit either to leave that dimension unrestricted. A window crossing midnight is expressed as two windows. Both use the server's fixed UTC offset, which never shifts for daylight saving.
- Generate a cryptographically random password and preserve it across ordinary reconciles. Publish `username`, `password`, and URL-encoded credentials in `http_proxy`, `https_proxy`, `HTTP_PROXY`, and `HTTPS_PROXY`, all using an `http://` Service URL. The cluster DNS domain defaults to `cluster.local` and can be set at operator startup. Never overwrite or take ownership of an unrelated Secret, even if `secretName` matches.

Example `ProxyUser` policy:

```yaml
allow:
  - targets: ["*.example.com", "192.0.2.0/24"]
    ports: ["443", "8443-8445"]
    operations: ["HTTP_CONNECT"]
    weekdays: ["1-5"]
    timePeriods: ["09:00:00-17:00:00"]
```

## Implementation

1. **API and config renderer** (`api/`, `internal/proxyconfig/`, generated CRDs, Go module files). Define the typed resources, schema defaults and validation, then render a deterministic single-listener config for the pinned 3proxy image. Validate each ACL token and range before rendering; never accept a raw directive or let missing required fields turn into wildcards. Render `auth strong`, validated user entries and user-specific ACLs, and always an explicit `deny *` before the listener directive. No password-bearing data belongs in ConfigMaps, status, events, or operator logs. Start with the upstream `3proxy/3proxy:1.0.5` release and pin the verified image digest; verify startup, the config mount path, non-root operation, and fixed-offset `TZ` behavior against that image.
2. **Reconcilers and manager** (`cmd/`, `internal/controller/`; depends on step 1). Have `ProxyUser` manage its credential Secret while `ProxyServer` independently checks namespace authorization, user ownership, deletion state, duplicates, and Secret ownership before rendering any allow rule. Index users by effective server reference and wire create/update/delete events in both directions. Reconcile missing or changed credentials without a cluster-wide Secret list/watch if possible: direct reads plus a bounded resync are sufficient for credential drift. Pending, unauthorized, conflicting, or unusable users contribute no allowance; an error for one user must not keep an old grant in the next desired config. Remove issued credentials when their reference becomes unauthorized or the server goes away; user deletion is handled by its Secret owner reference. Use conditions to distinguish credential issuance from the Deployment applying the new policy.
3. **Rollout and installation** (rollout logic with step 2; manifests, Dockerfile, and README in a separate task). Mount each rendered revision read-only from an immutable, versioned Secret owned by the server; change the pod template to reference the new revision. A rolling update keeps the old pod serving until a new pod is ready. Do not overwrite a runtime revision or prune it while a pod or rollout may still need it; clean up obsolete revisions after a successful rollout. Configure minimal operator RBAC, a readiness probe, non-root proxy containers without a Kubernetes API token, and examples for same-namespace and opt-in cross-namespace use.

## Risks and limits

- **Revocation is not instantaneous.** Old pods can still accept connections under the previous policy until they terminate. A stalled rollout prolongs that window; existing sessions may drop when an old pod terminates. A Secret update does not refresh environment variables already loaded by client containers.
- **Proxy ACLs are not a network boundary.** An allowed name can resolve to an internal IP, and an explicit any-target grant allows internal destinations too. No operator-managed egress filtering is installed, per the selected design. Apply cluster network policy separately if destinations or clients must be isolated.
- **The proxy hop is plaintext.** HTTPS CONNECT tunnels the origin TLS session, but does not encrypt proxy authentication on the client-to-proxy hop. Use only over trusted cluster networking. Restrict access to Secrets and enable Kubernetes Secret encryption at rest where appropriate.
- **Ownership matters.** Cross-namespace owner references are not used. Credentials belong to `ProxyUser`; Deployment, Service, and runtime revisions belong to `ProxyServer`. Check owner UIDs before updating, deleting, or trusting managed resources.

## Validation and review

- Run formatting, `go build ./...`, `go vet ./...`, existing tests if any, and verify repeatable CRD generation and manifest validity. Review each implementation task once its dependencies are available, then review the combined changes.
- After combined implementation approval, add focused tests for no-user deny-all, ACL input validation and rendering (including wildcard, port range, operation, and schedule), duplicate usernames, namespace glob matching and revocation, Secret ownership/password stability, and versioned rollout behavior.
- With a Kubernetes cluster and the pinned image, verify HTTP and CONNECT: anonymous or wrong credentials fail, a valid user succeeds only for a matching ACL object, a schedule uses the configured fixed UTC offset, unauthorized cross-namespace users do not get credentials, and deleting a user or removing their last matching namespace glob blocks new requests after rollout completion. Check that retained and newly started pods use the correct config revision. Report any builder, cluster, or registry blocker instead of treating unrun checks as passes.

References: [3proxy 1.0.5 config manual](https://github.com/3proxy/3proxy/blob/1.0.5/man/3proxy.cfg.5), [3proxy release](https://github.com/3proxy/3proxy/releases/tag/1.0.5), [Kubernetes Deployments](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/), [Secret behavior](https://kubernetes.io/docs/concepts/configuration/secret/), [owner reference rules](https://kubernetes.io/docs/concepts/architecture/garbage-collection/).
