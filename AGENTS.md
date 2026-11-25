# Repository guidance

## Request processing

- Apply these rules to every API implemented here.
- Transform requests only when a configured tenant and supported API,
  method, and path match.
- Pass unmatched tenants, APIs, methods, and paths through unchanged.
- The forwarding proxy owns authorization and endpoint exposure,
  including status, configuration, receivers, and other global endpoints.
- Limit ownership checks to matched resource operations.
- Configure backend lookups through the API's upstream field.
- Never derive lookup destinations from caller-controlled hosts or headers.

## Tests and checks

- Tests serve as executable examples. Do not add separate demo runners.
- Keep fixtures in the package's own testdata directory.
- Expose run and check commands through Make targets.
- Use the integration build tag for tests requiring external services.
- Use Go tooling and go-httpbin; do not add a Python dependency.
