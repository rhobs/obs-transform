# Alertmanager playground

Run a shared Alertmanager behind Envoy and ext_proc, with browser login
provided by navikt/mock-oauth2-server. All four services run in Docker
Compose. Only Envoy's HTTPS port is published, on loopback.

Requirements: Docker Compose v2, Go, and OpenSSL.

From the repository root:

```sh
make playground-up
```

Startup builds the service image, prepares local TLS and Envoy configuration,
starts the containers, and seeds two sample alerts per tenant using the
Alertmanager Go client through authenticated browser sessions.

| URL | Demo identity | Label scope |
| --- | --- | --- |
| https://prod-west.127.0.0.1.nip.io:8443 | Alice | `tenant=prod-west`, `namespace=payments`, `environment=production` |
| https://staging.127.0.0.1.nip.io:8443 | Bob | `tenant=staging`, `namespace=payments`, `environment=staging` |

The generated server certificates use a local CA. Accept the local certificate
warning for the tenant URLs and the login server at
https://auth.127.0.0.1.nip.io:8443/oidc/.well-known/openid-configuration.
Setup does not install a certificate or change the macOS trust store.

Open a tenant URL, choose its identity on the login page, and return to the
Alertmanager UI. Both tenant sessions can stay open in separate tabs. Trying
Alice on the staging hostname, or Bob on the production hostname, returns
403. Visit `/signout` on that tenant's hostname to clear its session and
return to the login page.

Try the alerts and alert-group views, create a silence, edit it, and expire
it. Open the other tenant's UI to check its separate alerts and silences.
The seeded alert names are the same in both tenants; their labels and
annotations identify the owning scope. Sample alerts last 24 hours and
`make playground-seed` refreshes them.

Envoy's OAuth2 filter handles authorization-code redirects and session
cookies. Its JWT filter verifies the access token and supplies claims as
metadata. RBAC checks the tenant hostname against those verified claims
before ext_proc applies label policies. The hostname does not select a
backend; all tenants use the configured Alertmanager upstream.
CLI clients can send an `Authorization: Bearer ...` header to the same tenant
URLs without browser cookies. Those requests skip the OAuth2 redirect and
still require JWT verification and the hostname's tenant policy.

Alertmanager status, configuration, and receivers describe the shared
backend. Alert and silence operations receive the configured label policies.
The mock login page is intended for local development and accepts the demo
identities without passwords.

| Command | Effect |
| --- | --- |
| `make playground-up` | Build, start, and seed the playground |
| `make playground-down` | Stop containers; preserve Alertmanager data |
| `make playground-reset` | Delete playground data, restart, and reseed |
| `make playground-seed` | Refresh sample alerts without restarting |
| `make playground-logs` | Follow container logs |
| `make test-playground` | Test login, UI assets, isolation, silences, and signout in disposable containers |

To use another port, keep the same setting for subsequent commands:

```sh
make playground-up PLAYGROUND_PORT=9443
make playground-seed PLAYGROUND_PORT=9443
```

Configuration and TLS material live in the ignored `playground/generated/`
directory. Each startup rotates the session key because restarting the mock
issuer also replaces its signing keys. Sign in again after a restart.
Alertmanager data lives in the Compose volume until reset.

nip.io resolves these hostnames to 127.0.0.1. If a local DNS resolver blocks
loopback answers, add this entry to your local hosts configuration:

```text
127.0.0.1 prod-west.127.0.0.1.nip.io staging.127.0.0.1.nip.io auth.127.0.0.1.nip.io
```

The Go setup and tests resolve them to loopback directly and do not depend
on external DNS.
