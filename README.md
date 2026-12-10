# 3po

A Kubernetes operator that runs namespaced [3proxy](https://github.com/3proxy/3proxy) HTTP forwarding and HTTPS CONNECT proxies. It has two namespaced resources in `3proxy.labhf.dev/v1alpha1`:

- `ProxyServer` owns one proxy Deployment (one pod), a ClusterIP Service, and immutable runtime config Secrets in its namespace.
- `ProxyUser` owns a generated credential Secret in its own namespace and declares the destinations that user may reach.

There is no webhook, reload sidecar, SOCKS listener, or raw 3proxy config.

## Releases

Pushing a `vX.Y.Z` tag publishes two artifacts for that version (`X.Y.Z` without the `v`):

- Image `ghcr.io/abihf/3po/operator:X.Y.Z` (linux/amd64).
- Helm chart `oci://ghcr.io/abihf/3po/chart` at version `X.Y.Z`. Its default image is the operator image from the same release.

There is no `latest` tag, and branch or PR builds are not published. Until a release is published, use the local build below. Package visibility is managed in GitHub's package settings; see [Private packages](#private-packages).

## Install

Run one operator installation per cluster. Helm and Kustomize are alternatives: both create the `3po-system` namespace and the cluster-scoped RBAC named `3po-manager`, so uninstall one before using the other.

Replace `X.Y.Z` with a released version before use.

### Install with Helm

Requirements: Helm 3.8 or later (OCI support), `kubectl`, and cluster access.

```sh
helm install 3po oci://ghcr.io/abihf/3po/chart --version X.Y.Z \
  --namespace 3po-system --create-namespace
```

Helm installs the CRDs from the chart's `crds/` directory on a fresh install.

To upgrade, apply the CRDs for the target version, and run the upgrade only if that succeeds. `--force-conflicts` lets server-side apply take over fields set by an earlier `kubectl apply` (for example from the Kustomize path).

```sh
helm show crds oci://ghcr.io/abihf/3po/chart --version X.Y.Z | kubectl apply --server-side --force-conflicts -f - && \
helm upgrade 3po oci://ghcr.io/abihf/3po/chart --version X.Y.Z --namespace 3po-system
```

Helm does not update CRDs on upgrade. Apply them explicitly whenever the schema changed; reapplying an unchanged CRD is harmless.

Pass your install-time overrides to `helm upgrade` again: repeat the same `-f` values files and `--set` flags, plus any new ones. This includes `imagePullSecrets` and `clusterDomain`.

Uninstall with `helm uninstall 3po --namespace 3po-system`. This leaves the CRDs, and any `ProxyServer` and `ProxyUser` objects, in place. Removing the CRDs deletes every `ProxyServer` and `ProxyUser` in the cluster, so do it only on purpose:

```sh
helm show crds oci://ghcr.io/abihf/3po/chart --version X.Y.Z | kubectl delete -f -
```

Chart values you may set with `--set` or `-f values.yaml`:

| Value | Default | Notes |
| --- | --- | --- |
| `image.repository` | `ghcr.io/abihf/3po/operator` | |
| `image.tag` | empty (chart `appVersion`) | Set only to run a different image tag. |
| `image.pullPolicy` | `IfNotPresent` | |
| `imagePullSecrets` | `[]` | List of `- name: <secret>` entries in the release namespace. See [Private packages](#private-packages). |
| `clusterDomain` | `cluster.local` | DNS domain used in client proxy URLs. Change it if your cluster uses another domain. |
| `resources` | 10m CPU request, 64Mi request, 256Mi memory limit | |

### Install with Kustomize (local build)

Requirements: Docker, `kubectl` (with kustomize built in), and cluster access.

```sh
docker build -t 3po:dev .

# Make 3po:dev reachable by the cluster: push it to a registry, or load it into a local cluster
# (for example kind: kind load docker-image 3po:dev).

kubectl apply -f config/crd/                       # CRDs first
kubectl apply -k config/default                    # namespace 3po-system, RBAC, manager
```

To upgrade, rerun `kubectl apply -f config/crd/` before `kubectl apply -k config/default`. Plain `kubectl apply` updates existing CRDs, so it is also the way to change a schema.

The manager image uses `imagePullPolicy: IfNotPresent`. After you rebuild and reload a local `3po:dev` tag, restart the manager so it runs the new image:

```sh
kubectl -n 3po-system rollout restart deployment/3po-controller-manager
kubectl -n 3po-system rollout status deployment/3po-controller-manager
```

To use a registry image, change `images:` in `config/manager/kustomization.yaml` (`newName`, `newTag`). For a release, set `newName: ghcr.io/abihf/3po/operator` and `newTag: X.Y.Z`. Kustomize has no pull secret setting, so for a private image attach one to the ServiceAccount as described in [Private packages](#private-packages). The manager is a single replica with `Recreate` and leader election off, so two managers never reconcile at once during an image change. Do not raise `replicas` without enabling leader election, which also needs a Lease RBAC rule.

Manager flags (set in `config/manager/deployment.yaml`): `--metrics-bind-address=0` (metrics off), `--health-probe-bind-address=:8081`, `--leader-elect=false`, `--cluster-domain=cluster.local` (the DNS domain used in client proxy URLs; change it if your cluster uses another domain).

Samples (replace every placeholder before use):

```sh
kubectl apply -k config/samples
```

## Private packages

If the image or chart is private, authenticate before you pull. Use a GitHub token with the `read:packages` scope. The prompts below read the token silently, so it does not appear on screen or in shell history.

```sh
read -r -p "GitHub username: " GHCR_USER
read -r -s -p "GitHub token (read:packages): " GHCR_TOKEN; echo

# Chart access for helm (stored for later helm commands on this machine).
echo "$GHCR_TOKEN" | helm registry login ghcr.io --username "$GHCR_USER" --password-stdin

kubectl create namespace 3po-system
kubectl -n 3po-system create secret docker-registry ghcr-pull \
  --docker-server=ghcr.io --docker-username="$GHCR_USER" --docker-password="$GHCR_TOKEN"
```

With Helm, pass the Secret name through `imagePullSecrets` (note the `name:` key):

```sh
helm install 3po oci://ghcr.io/abihf/3po/chart --version X.Y.Z \
  --namespace 3po-system --set 'imagePullSecrets[0].name=ghcr-pull'
```

Repeat the same `--set` on every `helm upgrade`, as described in [Install with Helm](#install-with-helm).

With Kustomize, attach the Secret to the manager ServiceAccount after `kubectl apply -k config/default`:

```sh
kubectl -n 3po-system patch serviceaccount 3po-controller-manager \
  -p '{"imagePullSecrets":[{"name":"ghcr-pull"}]}'
kubectl -n 3po-system rollout restart deployment/3po-controller-manager
```

GHCR package visibility is set in the package settings, not by the release workflow. If a package denies the release workflow access, grant the repository write access there.

## Choosing `nserver`

`nserver` lists 1 to 5 resolver IP addresses (no hostnames) that the proxy queries. Use a resolver that pods can reach and that resolves the names your users will request:

- The cluster DNS ClusterIP, which resolves cluster names and forwards the rest: `kubectl -n kube-system get svc kube-dns -o jsonpath='{.spec.clusterIP}'`.
- An internal recursive resolver reachable from pods.

Prefer IPv4. IPv6 resolver addresses are accepted, but the proxy runs with `-4`, so destinations resolve over IPv4 only. Verify any IPv6 setup in your cluster before you rely on it.

## ProxyServer

| Field | Default | Notes |
| --- | --- | --- |
| `nserver` | required | 1 to 5 IP addresses. |
| `port` | `3128` | Listening port inside the pod, 1024 to 65535. |
| `logformat` | `L%t %C %U %N %n %E %I %O` | Starts with `L` (local) or `G` (UTC). No `"`, `#`, `$`, or `\`. |
| `nscache` | `65536` | DNS cache entries, at least 256. |
| `maxconn` | `100` | Simultaneous connections per service, at least 1. |
| `timezone` | `UTC` | Fixed offset `UTC` or `±HH:MM` from `-12:00` to `+14:00`. Never shifts for daylight saving. Also applies to `weekdays` and `timePeriods`. `L` log timestamps use this offset; `G` timestamps are always UTC. |
| `allowedUserNamespaces` | empty | Namespace glob list. Only `*` is a wildcard (for example `team-*`, or `*` for all). `?` and `[...]` are rejected. |

Log format fields used in the sample (upstream 3proxy 1.0.5 meanings): `%U` user name, `%C` client address, `%n` requested hostname, `%q` requested port, `%E` result code, `%I` bytes in (from the client), `%O` bytes out (to the client). The `G` prefix stamps records in UTC. Since `%n` is the requested hostname, direct IPv4-literal targets appear as addresses.

The Deployment and Service are named `proxy-<server name>`. If that is not a DNS-1035 label of 63 characters or fewer (for example, the name contains dots), they are named `proxy-<first 12 hex of sha256(name)>`. Each rendered config is stored in an immutable Secret named `<runtime name>-<first 12 hex of sha256(config)>`. Those revision Secrets contain the cleartext user passwords; see [Security notes](#security-notes).

Status conditions:

- `RolloutComplete` (ProxyServer) reports the Deployment's rollout of the latest rendered revision. `False` with `InvalidSpec` or `ReconcileError` means the new config could not be produced, and the previously applied policy may still be serving. `False` with `ConfigTooLarge` means the rendered policy exceeded the size ceiling. A deny-all fallback is being rolled out or is serving, and the user policy is not applied.
- `CredentialsReady` (ProxyServer) is server-wide and reflects the last policy assembly. `True` means no eligible user with a non-empty `allow` was excluded. Users that are unauthorized or have empty `allow` rules do not count. Excluded users are named in the message, up to a limit, then a count. It can lag a newly created or changed user, and there is no per-user applied signal. To confirm one user, send a test request with its credentials after `RolloutComplete` is `True`.
- `CredentialReady` (ProxyUser) reports credential issuance only, not whether the policy is applied.

Clients reach the proxy at `http://proxy-<name>.<namespace>.svc.<cluster-domain>:<port>`.

## ProxyUser

| Field | Notes |
| --- | --- |
| `serverRef.name` | Required. Immutable. |
| `serverRef.namespace` | Defaults to the ProxyUser namespace. Immutable. |
| `username` | `[A-Za-z0-9._-]`, 1 to 64 characters. Immutable. Must be unique among users of the same server. |
| `secretName` | Name of the credential Secret in the ProxyUser namespace. Immutable. |
| `allow` | Access rules. Must be non-empty to be eligible; see below. |

### Namespace trust

- A ProxyUser in the same namespace as its ProxyServer is always allowed.
- Any other namespace must match at least one `allowedUserNamespaces` glob, matched against the whole namespace name. Only `*` is a wildcard: `?` and `[...]` are invalid. The CRD normally rejects invalid patterns. If an invalid stored pattern is still encountered, only cross-namespace users on that ProxyServer are excluded from the next render, and their owned credentials are revoked. Same-namespace users are unaffected. The exclusions appear in the aggregate `CredentialsReady` message. The reconcile does not fail as a whole.
- Every matching namespace is trusted to choose its own destinations. `*` trusts every namespace whose users can write `ProxyUser` objects.
- Removing a namespace's last matching glob revokes its grants. Its credentials are removed when the ProxyUser reconciles.
- Who can create grants: anyone with `create`/`update` on `proxyusers` in an allowed namespace can grant destinations on that server. Anyone who can create or update `proxyservers` in a namespace controls that server's resolver, port, and trust list.
- Duplicate usernames: if two eligible users on the same ProxyServer share a username, both are excluded. Across trusted namespaces this can deny both tenants, so pick unique usernames per server.

### Eligibility

A ProxyUser needs a non-empty `allow` list to appear in the config. A ProxyUser with an empty or absent `allow` still gets a credential Secret, but it contributes nothing, so requests with it are denied.

### Access rules (`allow`)

Each rule maps to one native 3proxy `allow` line. All fields within a rule must match; any matching rule allows the request.

- `targets` (required, non-empty): exact DNS names, native wildmasks, IPs, CIDRs, or IP ranges (`192.0.2.1-192.0.2.20`). Wildmasks use only a leading and/or trailing `*` (native 3proxy masks, not PCRE or regex). `*.example.com` does not match `example.com`. Names are lowercased and a trailing dot is dropped. A standalone `"*"` means any target and must be the only entry.
- `ports` (required, non-empty): single ports or ascending ranges (`443`, `8443-8445`), 1 to 65535. A standalone `"*"` means any port.
- `operations` (optional): `HTTP_GET`, `HTTP_PUT`, `HTTP_POST`, `HTTP_HEAD`, `HTTP_CONNECT`, `HTTP_OTHER`, `HTTP`, `HTTPS`. Omitted means `HTTP` (plain forwarding) and `HTTPS` (CONNECT). SOCKS operations are not supported. An empty list is rejected.
- `weekdays` (optional): day numbers or ranges (`1-5`). Ranges are inclusive at both ends, so `1-5` includes Friday. `0` and `7` are Sunday. Omitted means any day. The weekday is taken in the server's fixed `timezone` offset, not in UTC or the client's zone.
- `timePeriods` (optional): `HH:MM:SS-HH:MM:SS` windows in the same server's fixed offset. The start is inclusive and the end is exclusive, so `09:00:00-17:00:00` allows 09:00:00 and excludes 17:00:00. `24:00:00` is allowed only as the end. A window that crosses midnight is written as two windows. Omitted means any time. The offset never shifts for daylight saving, so a schedule that matches your local clock is correct only for the periods when that offset applies.

Missing required fields are rejected by the schema. A missing `targets` or `ports` never becomes a catch-all rule. Every rendered config ends with `deny *`. An invalid rule excludes only its user, and that user contributes nothing to the next config.

Example:

```yaml
allow:
  - targets: ["*.example.com", "192.0.2.0/24"]
    ports: ["443", "8443-8445"]
    operations: ["HTTP_CONNECT"]
    weekdays: ["1-5"]
    timePeriods: ["09:00:00-17:00:00"]
```

See `config/samples/` for same-namespace, cross-namespace, and any-target examples. The any-target example uses `"*"` and is only appropriate for a trusted namespace.

Known compatibility caveat: upstream 3proxy 1.0.5 can answer a plain HTTP request to a direct IPv4 literal (for example `http://192.0.2.10/`) with 403, even when a native IP-only rule allows it. The same destination over CONNECT to that IP succeeds. Use a hostname for plain HTTP where possible. Do not widen the policy (for example, to `"*"`) to work around this.

## Credentials and client configuration

### Credential Secret

The operator writes a client Secret named `secretName` in the ProxyUser namespace. Its keys are the four proxy URLs (`http_proxy`, `https_proxy`, `HTTP_PROXY`, `HTTPS_PROXY`). They are identical: each is `http://` with a URL-encoded username and password, pointing at the ClusterIP Service. The Secret has no standalone `username` or `password` keys. The password is generated once and kept across ordinary reconciles. An existing valid `http_proxy` URL preserves its password. A missing or malformed `http_proxy` URL causes a new password to be generated.

This client Secret is separate from the server runtime revision Secrets in the ProxyServer namespace. Those keep 3proxy's internal `users <name>:CL:<password>` config, and this change does not alter them.

Use it from a pod with `envFrom`:

```yaml
envFrom:
  - secretRef:
      name: ci-runner-proxy
```

Because the Secret holds only the four URL keys, `envFrom` exports only the proxy variables. Do not echo the environment (`env`, `printenv`, `set -x`) in CI logs, and do not log the proxy URL. Those values contain the password.

### Upgrading from the six-key Secret

Earlier releases also wrote `username` and `password` keys. On the next reconcile of an owned Secret, the operator removes those two keys and keeps the password from a valid `http_proxy` URL, so the password does not rotate. Host or port changes rewrite the URLs without rotating the password. A missing or invalid `http_proxy` URL grants nothing until the ProxyUser controller repairs it.

- Running clients keep their current environment, including the old `username` and `password` variables, until they restart.
- Workloads that reference `username` or `password` explicitly (for example with `secretKeyRef`) must switch to a URL key before you upgrade, because those keys vanish on reconcile. Otherwise the container fails to start when it next starts.
- Workloads that use `envFrom` need no change.
- Older operator releases expect a separate `password` key. If you roll back after the migration, they can rotate the credential. The release does not include a migration script or backward-compatible keys.

If a client pod's `envFrom` (or `secretKeyRef`) names a Secret that does not exist yet, the container does not start until the Secret appears, unless the reference is marked `optional`.

To keep in-cluster calls off the proxy, set `NO_PROXY` and `no_proxy` in the client (for example `.svc,.svc.cluster.local`, plus any direct IP ranges you need). The proxy variables apply to every HTTP(S) request the client makes unless excluded.

No sidecar is involved. Clients set the proxy variables and connect to the Service.

### What is ready when

Creating or changing an object is asynchronous. Check these states, in order:

1. **`ProxyUser` `CredentialReady=True`**: the credential Secret exists and is current in the user's namespace. This does not mean the proxy accepts the credential yet.
2. **`ProxyServer` `CredentialsReady=True`**: no eligible user with a non-empty `allow` was excluded in the last policy assembly. This is server-wide, can lag a newly created or changed user, and does not prove that one user is applied.
3. **`ProxyServer` `RolloutComplete=True`**: the Deployment runs the rendered revision everywhere. Only now does the policy apply to all new connections. `ConfigTooLarge` means this is the deny-all fallback, not the user policy.

Until step 3 completes, requests may be denied by the old or the new policy. A denial is not always a 407 (proxy authentication required). Clients that get a 407 or 403 during this window should wait for the conditions rather than retry in a loop.

Clients that read the Secret into their environment at start must restart after any change to Secret-derived values. Environment variables do not refresh when a Secret changes, so a running client keeps the old URL or password until it restarts.

## Rollout, revocation, and stale access

- Any change that affects the rendered config (`allow`, users, namespaces, server settings) creates a new revision. The Deployment performs a rolling update: a new pod must be ready before the old pod stops, so the old pod keeps serving the previous policy until it terminates.
- Revocation is therefore not instant. Old pods accept connections under the previous policy until they terminate. A stalled rollout extends that window. Existing sessions may drop when an old pod terminates.
- Removing a user's credential or grant blocks new requests only after `RolloutComplete` is true on the ProxyServer.
- Revision retention: after a healthy rollout, the Deployment keeps two old ReplicaSets (scaled to zero). Their revision Secrets stay until the ReplicaSets go away. A failed rollout can keep more revisions until the rollout is fixed or removed.

## Security notes

- **Revision Secrets contain cleartext passwords.** Each runtime config Secret in a ProxyServer namespace holds a `3proxy.cfg` with `users <name>:CL:<password>` lines for every eligible user on that server, including users from other namespaces. Anyone who can `get` or `list` Secrets in that ProxyServer namespace can read those passwords, including the current and recent revisions kept by scaled-to-zero ReplicaSets. Treat read access to Secrets in a ProxyServer namespace as equivalent to access to all its users' credentials.
- **Trust Secret access in both namespaces.** Users who can read a credential Secret in a ProxyUser namespace can use the proxy as that user. Users who can read Secrets in a ProxyServer namespace can use every user on that server. Grant Secret `get`/`list` RBAC narrowly in both places.
- **Encrypt Secrets at rest.** Revision Secrets and credential Secrets are stored in etcd. Enable Kubernetes encryption at rest for Secrets, and restrict backups accordingly.
- **Secret access is cluster-wide for the manager.** The manager ClusterRole grants `get`, `list`, `create`, `update`, and `delete` on Secrets in all namespaces. The operator only lists Secrets in ProxyServer namespaces, but RBAC cannot restrict that, and `list` returns Secret content. Treat the manager ServiceAccount (`3po-system/3po-controller-manager`) as able to read every Secret. Restrict who can use that ServiceAccount.
- **Plaintext proxy hop.** The Service is ClusterIP only and speaks plain HTTP. Proxy credentials cross the cluster network unencrypted. HTTPS origins are tunnelled with CONNECT, so the origin TLS session stays encrypted, but the client-to-proxy hop is not. Use it only on trusted cluster networking, and add NetworkPolicy if clients must be restricted.
- **Proxy ACLs are not a network boundary.** An allowed name can resolve to a private or cluster-internal address. An any-target grant (`"*"`) reaches internal destinations, including cluster services and private IPs. No operator-managed egress filtering is installed. Apply NetworkPolicy or other egress controls separately when destinations must be isolated.
- **Trusted namespaces.** A namespace that matches `allowedUserNamespaces` is trusted for destinations on that server. Use explicit namespace names rather than `*` unless every namespace that can write ProxyUser is trusted.
- **Ownership.** Cross-namespace owner references are not used. Credentials belong to the ProxyUser. The Deployment, Service, and revision Secrets belong to the ProxyServer. The operator checks owner UIDs before it updates or deletes a managed object, and it never adopts a Secret it does not own, even with a matching name.
- **Runtime containers** run as UID 65532, with a read-only root filesystem, no privilege escalation, all capabilities dropped, `RuntimeDefault` seccomp, no Kubernetes API token, and no ServiceAccount token mounted.

## Samples

`config/samples/` uses placeholder names only. Hosts are `*.example.test` and `api.example.test` (RFC 2606). Addresses are `192.0.2.0/24` (RFC 5737), and the resolver is `192.0.2.53`. Replace them before use.

- `proxyserver.yaml`: `ProxyServer` `proxy/egress`, port 8888, `maxconn` 32, the logformat shown, `allowedUserNamespaces: [team-a]`.
- `same-namespace-user.yaml`: `batch-job` in `proxy`, two rules. The first is a weekday window (`09:00:00-17:00:00`, end exclusive, server offset) on HTTPS CONNECT. The second is a concrete list.
- `cross-namespace-user.yaml`: `ci-runner` in `team-a` (opt-in) with concrete targets, CONNECT only.
- `any-target-user.yaml`: `any-target-example` in `team-a` with `"*"` targets for HTTP on port 80 and CONNECT on port 443.

## Validation

- `kubectl kustomize config/default` and `kubectl kustomize config/samples` render without errors.
- `docker build -t 3po:dev .` builds the manager image (distroless, nonroot UID 65532, entrypoint `/manager`).
- `go build ./...` and `go vet ./...` build the operator.
- A manual run against the pinned 3proxy 1.0.5 image verified the fixed-offset schedule inside and outside its window, HTTP by hostname, and CONNECT. That run was manual, not part of CI.
