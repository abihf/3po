# 003 — URL-only ProxyUser Secrets

## Scope

Make the generated **client Secret** safe to use with `envFrom` without injecting standalone `username` and `password` variables. Keep the existing `http_proxy`, `https_proxy`, `HTTP_PROXY`, and `HTTPS_PROXY` URL keys; they contain identical authenticated URLs. Supersedes the credential key list in plan 001. No changes to CRDs, Helm values, or server runtime Secret format.

## Changes

1. Share one parser between both controllers. Read credentials from the lowercase `http_proxy` URL with `net/url`; require an HTTP URL with a host, the expected username, and a valid password token. Do not use the legacy fields as a fallback or expose a URL or raw parse error in logs or status. Retain all ownership checks.
2. Generate only the four proxy URL keys. On the next reconcile of an existing owned Secret, remove `username` and `password` while preserving the password from a valid `http_proxy` URL. Host and port changes rewrite the URLs without rotating the password. A missing or invalid URL contributes no grant until the user controller repairs it.
3. Update the [README](../../README.md) Secret and upgrade guidance. `envFrom` loads the keys on container start; already-running containers do not lose the old variables until restarted. Older operator versions expect a separate `password` key and can rotate credentials if rolled back after migration.

## Validation

- Build and vet the change, then review the two controllers together to ensure both accept existing URLs before removing the redundant fields. Preserve existing chart and release workflow changes.
- After combined implementation approval, update the envtest expectations and check that a legacy six-key Secret becomes a four-key Secret with the same password and usable config. Verify URL-only Secrets still support policy edits and ownership checks, and that malformed URLs cannot grant access or leak their contents.
