# obs-transform

An Envoy `ext_proc` server that processes and transforms requests for
open-source observability backends.

Applies policy-driven transformations to Prometheus, Loki, and Alertmanager
queries and API requests. Common Expression Language (CEL) conditions
select which policies apply to each request.

Use it when teams share an observability backend and requests need
consistent label constraints for tenants, namespaces, or environments.
Clients keep using the backend's HTTP API through your gateway; policies
apply the configured transformations to their requests.

## Supported backends

| Backend      | What it does                                                                  | Why use it?                                                                                                      |
|--------------|-------------------------------------------------------------------------------|------------------------------------------------------------------------------------------------------------------|
| Prometheus   | Applies label matchers to PromQL queries and label/series discovery.                   | Scope metric queries to a tenant, namespace, or environment without relying on callers to include those filters. |
| Loki         | Applies label matchers to LogQL queries and label/stream discovery.                       | Restrict which indexed log streams a caller can query, including selectors in pipelines and metric expressions.  |
| Alertmanager | Filters alert and silence reads, labels writes, and checks silence ownership. | Share an Alertmanager while controlling which alerts and silences each tenant can see or change.                 |

All three backends support ordered, conditional matcher policies using CEL.
Conditions can use trusted caller attributes, verified JWT claims, and
Envoy request properties.

The service supports multiple tenants and API mount paths, Prometheus
metrics, structured logs, and optional OpenTelemetry tracing.

## How it fits

Envoy handles authentication, authorization, routing, and request buffering.
It forwards trusted identity metadata to obs-transform, which applies the
configured tenant's policies before Envoy sends the request to the backend.
The backend continues to store data and execute its own API operations.

Only configured tenants and supported API, method, and path combinations
receive policy processing. Missing or unknown tenants, unconfigured APIs,
and unmatched methods or paths pass through unchanged. Responses pass
through unchanged too. Configure endpoint exposure and access rules in Envoy.

Loki policies constrain indexed stream selection. They do not replace
Loki's native tenant configuration, and pipeline stages can still change
the labels displayed in query results.

## Processed API operations

Clients send these requests through your gateway. Paths are relative to
each configured backend mount.

| Backend      | Methods                 | Endpoint                                         | Policy behavior                                                                 |
|--------------|-------------------------|--------------------------------------------------|---------------------------------------------------------------------------------|
| Prometheus   | `GET`, `POST`           | `/api/v1/query`, `/api/v1/query_range`           | Apply matching policies to every vector selector.                               |
| Loki         | `GET`, `POST`           | `/loki/api/v1/query`, `/loki/api/v1/query_range` | Apply matching policies to every stream selector.                               |
| Prometheus   | `GET`, `POST` | `/api/v1/labels`, `/api/v1/series` | Apply policies to every `match[]` selector. |
| Prometheus   | `GET` | `/api/v1/label/<name>/values` | Apply policies to every `match[]` selector. |
| Loki         | `GET` | `/loki/api/v1/labels`, `/loki/api/v1/label/<name>/values` | Apply policies to the `query` stream selector. |
| Loki         | `GET`, `POST` | `/loki/api/v1/series` | Apply policies to every `match[]` selector. |
| Alertmanager | `GET`, `HEAD`           | `/api/v2/alerts`, `/api/v2/alerts/groups`        | Add protected label filters.                                                    |
| Alertmanager | `GET`, `HEAD`           | `/api/v2/silences`                               | Add protected label filters.                                                    |
| Alertmanager | `POST`                  | `/api/v2/alerts`                                 | Set protected labels on every submitted alert.                                  |
| Alertmanager | `POST`                  | `/api/v2/silences`                               | Enforce silence matchers and check ownership when updating an existing silence. |
| Alertmanager | `GET`, `HEAD`, `DELETE` | `/api/v2/silence/{id}`                           | Check ownership before forwarding the read or expiration.                       |

Label discovery adds a selector when one is omitted and a policy matches.
Series requests require at least one selector. Repeated selectors in the
URL and form body each receive the matching policies.

Prometheus `info()` queries are currently rejected. Ingestion, ruler,
administration, and other endpoints outside this table pass through.
Alertmanager's status, configuration, and receivers describe the shared
backend; their exposure belongs to the gateway.

## Configure a policy

This example scopes a team's Prometheus queries using identity metadata
provided by the gateway. Save it as `policy.yaml` and adapt the metadata
source to your deployment.

```yaml
data_sources:
  attributes:
    namespace: gateway.identity
    key: attributes
    tenant: tenant_id

tenants:
  - name: team-a
    prometheus:
      policies:
        - name: team-metrics
          match: 'true'
          mode: replace
          matchers:
            - name: tenant
              operator: "="
              from_attribute: tenant_id
            - name: namespace
              operator: "="
              from_attribute: namespace
        - name: environment-scope
          match: 'has(attributes.environment) && attributes.environment != "all"'
          mode: append
          matchers:
            - name: environment
              operator: "="
              from_attribute: environment
```

The first policy always enforces tenant and namespace. The second uses a
CEL condition to add an environment constraint when the trusted attributes
include an `environment` other than `all`.

For a caller whose trusted attributes contain `tenant_id: team-a` and
`namespace: payments`, with `environment: production`, a query such as:

```promql
rate(http_requests_total{job="api"}[5m])
```

receives the configured constraints:

```promql
rate(http_requests_total{job="api",tenant="team-a",namespace="payments",environment="production"}[5m])
```

`replace` replaces existing matchers for the policy's label names.
`append`, the default, retains existing matchers and adds the policy's
constraints. Matching policies run in configuration order.

The [configuration guide](docs/configuration.md) covers all three backends,
conditional policies, trusted metadata, mount paths, and Envoy integration.
The [example policy](example.api.yaml) includes multiple tenants and
conditions based on attributes, JWT claims, and request properties.

## Run the service

Build from source with Go 1.27.5 or later and Make:

```sh
make build
./bin/obs-transform -config-file=policy.yaml
```

Policies are loaded once at startup. Invalid configuration prevents startup;
restart the service after changing the policy file. Omitting `-config-file`
runs the service in pass-through mode.

| Flag             | Default | Purpose                                                  |
|------------------|---------|----------------------------------------------------------|
| `-config-file`   | unset   | Tenant policy YAML file.                                 |
| `-grpc-addr`     | `:9000` | Plaintext gRPC endpoint for Envoy.                       |
| `-http-addr`     | `:8080` | HTTP health and metrics listener.                        |
| `-log-level`     | `info`  | Minimum log level: `debug`, `info`, `warn`, or `error`.  |
| `-otlp-endpoint` | unset   | OTLP/gRPC collector URL; tracing is disabled when unset. |

To build and run a container with your policy:

```sh
make image-build IMAGE=obs-transform:local
docker run --rm -p 9000:9000 -p 8080:8080 \
  --mount "type=bind,src=$(pwd)/policy.yaml,dst=/etc/obs-transform/policy.yaml,readonly" \
  obs-transform:local -config-file=/etc/obs-transform/policy.yaml
```

The image runs as a non-root user. The mounted policy must be readable
by UID 65532, and backend lookup addresses must be reachable from the container.

## Health and observability

| Endpoint       | Purpose                                                                                         |
|----------------|-------------------------------------------------------------------------------------------------|
| `GET /livez`   | Liveness check.                                                                                 |
| `GET /readyz`  | Readiness check; returns `503` before serving or during shutdown.                               |
| `GET /metrics` | Prometheus metrics for policy outcomes, policy duration, ownership lookups, and the Go process. |

Logs are structured text on stderr. Enable `-log-level=debug` for policy
outcomes and request processing details.

Set `-otlp-endpoint=http://collector:4317` to export traces, or use an HTTPS
origin for TLS. Traces show policy decisions, query changes, and silence
ownership checks. Query snapshots include caller and resolved matcher values;
account for that when granting access to trace storage.

Use Envoy's metrics for request counts, HTTP status codes, transport failures,
and end-to-end latency. Request size and buffer policies belong to Envoy.

## Development checks

```sh
make fmt lint test-race vuln
make test-fuzz
make test-e2e
```

Container tests require Docker and exercise real Prometheus, Loki, and
Alertmanager backends through Envoy with a mock identity provider.
Unit tests and race tests run without Docker.
