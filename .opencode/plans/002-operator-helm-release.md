# 002 — Publish the 3po operator image and Helm chart

## Scope

A pushed release tag such as `v0.1.0` publishes `ghcr.io/abihf/3po/operator:0.1.0` (Linux AMD64) and `oci://ghcr.io/abihf/3po/chart:0.1.0`. The chart installs both CRDs on a fresh cluster and defaults to the operator image from the same release. No `latest` tag or publishing from branch or PR builds. Preserve the existing Kustomize install path and operator behavior.

## Steps

1. **Container** (`Dockerfile`, `.dockerignore` if needed). Reuse the existing multi-stage Dockerfile: it already builds `./cmd/manager` and runs it as non-root on distroless. Validate the Linux AMD64 build and entrypoint; change the Dockerfile only if verification reveals a build or runtime issue.
2. **Chart** (`chart/`). Set `Chart.yaml` name to `chart`, because Helm uses that name as the final OCI path segment. Install a ServiceAccount, the existing cluster RBAC permissions, and a single hardened operator Deployment with `Recreate` strategy and the existing health probes. Use the Helm release namespace. Expose image repository, tag override, optional pull secrets, and cluster domain; default the tag to `.Chart.AppVersion`. Copy the two existing generated CRDs verbatim into `chart/crds/` and keep `config/crd/` as the source of truth.
3. **Release workflow** (`.github/workflows/release.yml`, after the image and chart are ready). Trigger on `v*.*.*` tag pushes and validate a `vX.Y.Z` release version before logging in. Check CRD copies and lint/package the chart with both `version` and `appVersion` set to `X.Y.Z`. Authenticate to GHCR with `GITHUB_TOKEN` and only `contents: read` and `packages: write`. Publish the AMD64 image with its repository source label, then push the chart with `helm push … oci://ghcr.io/abihf/3po` so its final repository is `/chart`.
4. **Install and release docs** (`README.md`). Document Helm install and upgrade, the existing local/Kustomize flow, publishing by tag, registry authentication for private packages, and CRD update instructions. Note that Helm and Kustomize are alternatives, not simultaneous installations.

## Risks and limits

- Helm installs files under `crds/` on a fresh install but does not upgrade or uninstall them. Apply updated definitions explicitly when the API schema changes. The release workflow rejects drift between the bundled and generated definitions.
- GHCR package visibility is managed outside the workflow. If an existing package denies the workflow access, grant the repository write access in its package settings. Private charts require registry login; private images require cluster pull credentials.
- The registry does not publish the image and chart atomically. Push the image first so a published chart never intentionally points to an image that has not been uploaded by that run. If the chart push fails, rerun after resolving the error.

## Validation and review

- Build for `linux/amd64`, inspect platform and non-root user, and run the operator's `--help` in the built image. Run existing Go tests.
- Run `helm lint`, render with `--include-crds` into a non-default namespace, and confirm RBAC subjects, CRDs, probes, security settings, and the release image. Package a sample release and verify chart metadata and the resulting image reference. Use a disposable OCI registry to verify push/pull at the `/chart` suffix if available.
- Check GitHub Actions syntax with `actionlint` and verify the tag parser accepts a release tag and rejects malformed or unsafe values. Do not push tags or packages to GHCR while validating this change.
- Review implementation tasks as their dependencies become available, followed by a combined review. Add new unit tests only after combined implementation approval if review identifies a need.

References: [Helm OCI registries](https://helm.sh/docs/topics/registries/), [Helm CRD lifecycle](https://helm.sh/docs/chart_best_practices/custom_resource_definitions/), [GitHub Container Registry](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry).
