# obs_ext_proc

A Go service for Envoy v3 external processing over gRPC. It applies tenant
label policies to Alertmanager requests and Prometheus and Loki queries.

Without a policy file, the server passes messages through. With
`-api-config`, it applies tenant label policies to Alertmanager v2 reads
and writes and ordered CEL policies to Prometheus and Loki queries. Response messages pass through. The server consumes messages
without a reply in observability mode; that mode does not enforce policies.

Supported body modes are `NONE`, `BUFFERED`, `BUFFERED_PARTIAL`, and
`STREAMED`. The server rejects `FULL_DUPLEX_STREAMED` with gRPC status
`Unimplemented`. That mode needs a different body response protocol.
Empty processing requests return `InvalidArgument`. Matched Alertmanager
writes require `BUFFERED` request bodies, even though pass-through streams
support the other body modes listed above.

See the [Envoy processing protocol][protocol] for message semantics.

## Layout

```text
cmd/obs-ext-proc/             Configuration, dependency wiring, and signals
internal/pkg/server/         Flags, listeners, probes, and shutdown
internal/pkg/extproc/        Envoy mapping and tenant processor selection
internal/pkg/processor/      Transport-independent processor interface
internal/pkg/alertmanager/   Alertmanager processing, validation, and lookups
internal/pkg/prometheus/     PromQL parsing, policy pipelines, and mutations
internal/pkg/loki/           LogQL parsing, policy pipelines, and mutations
internal/pkg/expression/     Reusable Boolean CEL compilation and evaluation
internal/pkg/observability/  Structured logging and Prometheus metrics
e2e/                        Docker E2E tests with real backends and mock OAuth
pkg/api/                    Tenant policy types and YAML validation
example.api.yaml            Example tenant policy configuration
```

The `pkg/api` package defines the configuration contract. The binary loads
the policy, creates one backend with `alertmanager.NewBackend(...)`, and
constructs tenant processors with `backend.NewProcessor(...)`. All tenant
processors share the backend's HTTP client and connection pool. Each keeps
its own label policy, and request state is separate for every request.
The binary injects the processors into the ext_proc service and closes the
backend once the server has stopped. The server receives the configured
service and manages listeners and shutdown.

The `processor.Processor` interface accepts headers and structured request inputs,
then returns a request processor and a mutation or rejection. Returning a nil
request with no rejection means the API, method, or path does not match.
Request processors handle subsequent bodies and keep state for one request.
The interface uses plain Go types. The ext_proc package selects processors by
tenant, maps Envoy messages into those types, and maps results back to Envoy.
API packages own path matching, policy resolution, validation, transformations,
and backend lookups. Alertmanager dependencies stay in its package and the
binary's wiring.

Matcher replacement uses prom-label-proxy's exported
`injectproxy.NewPromQLEnforcer(...).EnforceMatchers` method for Alertmanager
filters and silence matchers. This project supplies the Envoy and JSON
adapters, including label injection into submitted alerts. It checks silence
ownership against the configured upstream using Alertmanager's generated Go
API client, without running prom-label-proxy's HTTP handlers.

## Tenant policy API

[example.api.yaml](example.api.yaml) defines an attributes source and
Prometheus, Loki, and Alertmanager policies. Set `-api-config` to load a
policy file once at startup. Invalid configuration prevents either listener
from opening. Replace the metadata placeholders before using this example.

```yaml
data_sources:
  attributes:
    namespace: REPLACE_WITH_FILTER_METADATA_NAMESPACE
    key: REPLACE_WITH_ATTRIBUTES_KEY
    tenant: tenant_id

alertmanager:
  upstream: http://alertmanager.observability.svc:9093

tenants:
  - name: prod-west
    alertmanager:
      path_prefixes: ["", /alertmanager]
      labels:
        - name: tenant
          from_attribute: tenant_id
        - name: namespace
          from_attribute: namespace
        - name: environment
          value: production
```

### Data sources and labels

The `data_sources.attributes` source selects one metadata object. It reads from
`ProcessingRequest.metadata_context.filter_metadata[namespace]` and uses
`key` to select the attributes object within that namespace. Replace the
namespace and key placeholders with the locations used by your deployment.
Configuration does not create or populate metadata.

`key` is one field name or a list of fields for nested objects. A string
such as `request.attributes` selects that literal field name. Use
`[request, attributes]` to select an `attributes` object inside a `request`
object. Paths do not index arrays or parse JSON strings.

The source's `tenant` setting names the field used to select a tenant by
exact name. Each label's `from_attribute` names a field in the same object.
These field names are literal keys, not dotted paths. No separate source
declaration is needed for each attribute. The package does not depend on a
particular authentication or authorization service.

For example, an Envoy instance or a standalone gRPC client can supply
these inputs for the configuration above:

```json
{
  "metadata_context": {
    "filter_metadata": {
      "REPLACE_WITH_FILTER_METADATA_NAMESPACE": {
        "REPLACE_WITH_ATTRIBUTES_KEY": {
          "tenant_id": "prod-west",
          "namespace": "payments"
        }
      }
    }
  }
}
```

This is the metadata portion of a `ProcessingRequest`. A client must also
set the headers, body, or trailers message for its processing stage.
Deployments must arrange for the configured metadata to come from their
trusted authentication or authorization filters. The API selects inputs;
it does not authenticate the caller.

Each label declares exactly one literal `value` or `from_attribute` field.
Literal and resolved values must be nonempty strings. Values are used
unchanged, including whitespace. Quote numeric or Boolean text, such as
`value: "123"` or `value: "true"`; YAML numbers and Booleans are rejected.

Configuration requires an attributes source with `namespace`, `key`, and
`tenant` settings and at least one tenant policy. Each tenant configures
Prometheus, Loki, Alertmanager, or a combination. Alertmanager policies require a global
Alertmanager `upstream` URL and at least one label. Query-only
configurations need no upstream. Tenant names are unique across the file.
Alertmanager label names are unique within a policy. Names, namespaces, field references, and path components must be
nonempty and have no surrounding whitespace or control characters. Attribute
values are supplied at request time and are not validated against a separate
configuration registry.

The top-level `alertmanager.upstream` is the trusted Alertmanager base URL
used for every tenant's silence ownership lookups. It can include a deployment
path prefix. It must use HTTP or HTTPS and have no embedded credentials,
query, or fragment. The processor never uses the incoming request host to
select this destination. This setting does not change the forwarding proxy's
upstream routing.

Applications can decode a file or any other reader independently:

```go
config, err := api.Decode(reader) // import "obs_ext_proc/pkg/api"
```

`Decode(io.Reader)` accepts exactly one YAML document, rejects unknown
fields and duplicate mapping keys, and calls `API.Valid()`. It returns
an empty configuration on error. Go callers can also construct the types
directly and call `Valid()` before use. Test fixtures live in the API
package's own `testdata` directory.

### API mount paths

Each tenant's `alertmanager.path_prefixes` lists the frontend mounts that
receive its policy. Omit it to use standard `/api/v2/...` paths, equivalent
to `[""]`. For a root UI gateway and a CLI gateway mounted at `/alertmanager`,
use `["", "/alertmanager"]`. Both gateways can share one processor and backend.

The list must be nonempty and contain unique prefixes. An empty string means
the root mount. Other entries must start with `/` and have no trailing slash,
dot segments, percent escapes, whitespace, backslash, query, or fragment.
Use `""` instead of `/`. A list containing only `/alertmanager` matches only
that mount; unconfigured paths pass through unchanged. The forwarding proxy
owns authorization and endpoint exposure.

The processor matches supported operations relative to each mount and keeps
the original path when mutating query parameters. Silence ownership lookups
use `alertmanager.upstream`, including its configured backend base path,
independently of the frontend prefixes. The forwarding proxy owns path
rewrites before sending requests to the API backend.

### Processing contract

The request processor follows these rules:

- Apply a policy only when the tenant input resolves to an exact configured
  name. Missing, invalid, or unmatched tenant inputs pass through unchanged.
- Process only supported API, method, and path combinations. Everything else
  passes through unchanged. This rule applies to every API added here.
- The forwarding proxy owns endpoint exposure and authorization. Global
  status/configuration APIs, receivers, and static assets pass through.
- For a matched tenant, resolve every configured label before changing the
  request. Reject the request if a required label input is missing, empty,
  or not a string. Do not apply a partial policy.
- Policy values replace caller-supplied values for the same label name.
  For matcher lists, replace all same-name matchers with one equality
  matcher. Preserve unrelated labels, matchers, parameters, and body fields.

An Alertmanager policy applies to all these label-bearing operations:

| Request | Transformation |
| --- | --- |
| `GET/HEAD /api/v2/alerts` | Enforce labels as `filter` equality matchers. |
| `GET/HEAD /api/v2/alerts/groups` | Enforce labels as `filter` equality matchers. |
| `GET/HEAD /api/v2/silences` | Enforce labels as `filter` equality matchers. |
| `POST /api/v2/alerts` | Set labels on every alert in the request array. |
| `POST /api/v2/silences` | Check existing ownership for updates, then enforce matchers. |
| `GET/HEAD /api/v2/silence/{id}` | Check ownership before forwarding the read. |
| `DELETE /api/v2/silence/{id}` | Check ownership before forwarding expiration. |

The Docker E2E suite checks alert labels, filters, and silence matchers
against the real Alertmanager for each supported operation.

For a matched silence read, expiration, or update, the processor first reads
the existing silence from `upstream`. Every configured label must have an
exact positive equality matcher with the resolved value. Regex and negative
matchers do not prove ownership. A missing or foreign silence returns `404`.
Forwarded update bodies retain their requested ID after the ownership check
and matcher injection.
Malformed IDs and ambiguous JSON `id` field casing are rejected on matched
updates. New silences do not require an ownership lookup.

Lookups have a 500 ms timeout and a 1 MiB response limit. Redirects are not
followed. Caller cookies and Authorization headers are not forwarded, and
proxy environment settings are not used. Configure Envoy's ext_proc message
timeout above 500 ms to allow time for the check. Lookups use fresh backend
state for each request; ownership decisions are not cached.

Supported paths are the standard `/api/v2` paths above. Other paths and
methods pass through. The processor does not clear Envoy's route cache.

Matched writes require `Content-Type: application/json` and an uncompressed
body. JSON media type parameters and `Content-Encoding: identity` are
accepted. Envoy must send request headers and use `BUFFERED` request body
mode. The processor verifies the body mode sent in `protocol_config` and
updates content length after changing JSON. Incoming and transformed bodies
are limited to 1 MiB. Set Envoy's request buffer limit to the same value.

| Condition for a matched request | HTTP response |
| --- | --- |
| Missing, empty, or non-string label attribute | `403` |
| Malformed filters or invalid JSON structure | `400` |
| Missing JSON body | `400` |
| Body exceeds 1 MiB | `413` |
| Unsupported content type or content encoding | `415` |
| Write body mode is missing or is not `BUFFERED` | `500` |
| Existing silence is missing or outside the resolved label scope | `404` |
| Silence lookup fails or returns an invalid response | `502` |
| Silence lookup times out | `504` |

Error responses use generic messages. Logs omit attributes, filters, and
body content. The processor does not validate the complete Alertmanager
schema; the backend still validates timestamps and other required fields.

## Prometheus query policies

Configure ordered policies under `tenants[].prometheus.policies`, as shown
in [example.api.yaml](example.api.yaml).
Each policy has a unique `name`, a Boolean CEL `match`,
an optional `mode` (default `append`), and a nonempty `matchers` list.
Matchers support `=`, `!=`, `=~`, and `!~`, with exactly one literal `value`
or string `from_attribute`. Empty string values and repeated label names
are valid. Literal regex patterns are checked at startup; attribute-backed
patterns are checked when a matching policy resolves them.

The processor parses each query once and applies every matching policy in
order to every vector selector. `append` preserves existing matchers;
`replace` removes all matchers for names supplied by that policy before
adding its complete matcher list. A later replacement can remove matchers
added by an earlier policy. Only identical name/operator/value triples are
deduplicated. Contradictory valid matchers retain Prometheus semantics.
A nonmatch leaves the current query unchanged; errors reject the entire
request without forwarding an intermediate result.

CEL has exactly three roots: `attributes`, `jwt`, and `envoy`, each a
`map(string, dyn)`. Nested objects, lists, and scalar types are preserved.
Use guards such as `has(jwt.iss)` for optional fields and brackets for
literal dotted keys. Tenant selection and `from_attribute` still read
literal top-level keys and require strings. CEL cannot inspect query text,
selectors, or earlier policy results. Programs are compiled at startup and
limited to 10,000 evaluation cost units per policy per request.

The optional `data_sources.jwt.namespace` identifies verified JWT metadata
from Envoy's JWT filter. The adapter unwraps exactly one provider payload
as `jwt`; no JWT binds an empty map. Policies referencing `jwt` require
this source. Tokens are verified by the gateway, and ext_proc never decodes
Authorization headers. Malformed verified payloads reject matched requests
using JWT policies.

Native properties come from `ProcessingRequest.attributes`, independently
of metadata sources. Configure Envoy's ext_proc filter to forward properties
used by policies, for example:

```yaml
request_attributes:
  - request.method
  - request.url_path
  - request.host
  - connection.requested_server_name
  - source.address
```

These become `envoy.request.method`, `envoy.request.url_path`, and so on.
The URL path retains the frontend mount prefix and excludes the query
string. TLS SNI is `envoy.connection.requested_server_name`. Unavailable
properties are absent and require guards if optional.

Supported operations are `GET` and `POST` on `/api/v1/query` and
`/api/v1/query_range`, relative to the tenant's `prometheus.path_prefixes`.
Prefix defaults, validation, and path preservation match Alertmanager.
Resolve exactly one nonempty `query` across URL and form parameters.
POST bodies require `application/x-www-form-urlencoded`, no compression,
and Envoy `BUFFERED` mode. A bodyless POST may carry its query in the URL.
The incoming and transformed body limits are 1 MiB. Other parameters are
preserved, and body mutations update content length. Envoy must retain the
selected route when query parameters change.

Malformed queries, duplicate or missing query parameters, and `info()`
return `400`. Missing or non-string matcher attributes return `403`.
Unsupported body types or encodings return `415`; oversized bodies return
`413`. CEL errors, cost exhaustion, invalid resolved regex patterns, and
incorrect POST body modes return generic `500` responses. Unknown tenants,
unconfigured APIs, and unsupported methods or paths pass through. The
gateway owns authorization and route exposure.

See [the design](docs/prometheus-cel-policies.md) for the full policy contract.

## Loki query policies

Configure `tenants[].loki` with `path_prefixes` and ordered `policies`, as
shown in [example.api.yaml](example.api.yaml). CEL inputs, matcher bindings,
append/replace behavior, error handling, and form transport follow the
Prometheus policy contract above.

Supported operations are `GET` and `POST` on `/loki/api/v1/query` and
`/loki/api/v1/query_range`, relative to each configured prefix. The default
is the root mount; `["", /logs]` also supports `/logs/loki/api/v1/query`
and `/logs/loki/api/v1/query_range`. Unrelated parameter bytes are preserved.

The processor uses Loki 3.7.10's LogQL parser and walks every stream selector,
including selectors in metric expressions and both binary operands.
Line filters, parsing stages, formatting, unwrap operations, aggregation,
and vector matching retain their query semantics. A nonmatching pipeline
preserves the original query bytes. Rewritten queries are validated again.
Loki requires at least one matcher per selector that does not match the
empty string. Invalid queries, replacements that break this requirement,
and queries reaching the parser's 128 KiB limit return `400`.

Labels, label values, series, tail, ingestion, deletion, ruler, formatting,
and administrative endpoints pass through. Configure their exposure and
authorization in the forwarding proxy. No Loki upstream is needed because
query processing performs no backend lookups. This scopes indexed streams;
pipeline stages can still change labels displayed in query results.

The implementation follows the [Loki HTTP API](https://grafana.com/docs/loki/latest/reference/loki-http-api/)
and [LogQL documentation](https://grafana.com/docs/loki/latest/query/).
The selector enforcement approach is also informed by obs-api's
`api/logs/v1/labels_enforcer.go`.

## Container E2E tests

Run the complete stack with Docker and Testcontainers for Go:

```sh
make test-e2e
```

This builds the service image, starts an isolated Docker network, and runs:

```text
mock-oauth2-server -> signed test JWTs
Go clients -> Envoy jwt_authn -> ext_proc -> Alertmanager / Prometheus / Loki
```

Envoy fetches the mock issuer's JWKS and verifies signatures, issuer,
audience, and expiry. Verified claims become the configured metadata input
to ext_proc. No real identity provider or credentials are needed.

The suite drives the real Alertmanager through Envoy using Alertmanager's
generated Go API client. It checks stored alert labels and silence matchers,
tenant and namespace isolation, filtered alert groups and silence lists,
ownership, updates, and expiration. A second client connects directly to the
backend to confirm mutations and verify denied operations leave silences
unchanged. Tests also cover authentication failures, header spoofing, required
attributes, unmatched requests, and metrics. Direct HTTP requests exercise
malformed bodies, body limits, and unsupported methods. Failure cases stop
the suite's own Alertmanager and processor containers to check lookup errors
and Envoy's failure behavior.

A separate Prometheus stack enables the remote-write receiver, seeds
distinguishable series, and verifies them directly and through Envoy using
the Prometheus Go API client. It checks returned series, values, and range
timestamps, plus authentication failures against the mock OAuth server.
It covers root and prefixed paths, GET and POST, range queries, two JWT issuers, native
Envoy properties, ordered constraints, regex and negative matchers, missing
labels, and errors. Envoy counters verify rejected requests never reach
Prometheus.

The Loki stack seeds separate log streams and checks returned lines and
metric values through Envoy. It covers tenant, namespace, and environment
constraints, pipelines, binary metric expressions, root and prefixed paths,
GET and POST, policy failures, authentication, and pass-through endpoints.
All three stacks run under `make test-e2e`.

Images use fixed version tags. Envoy, Alertmanager, Prometheus, Loki, and the Go
builder come from `docker.io`; mock-oauth2-server comes from its published
`ghcr.io/navikt/mock-oauth2-server` image. Backend suites and fixtures live
under [e2e/alertmanager](e2e/alertmanager),
[e2e/prometheus](e2e/prometheus), and [e2e/loki](e2e/loki), each with its own `testdata` directory.
Shared Docker, HTTP, and OAuth helpers live under `e2e/internal/testutil`.
Testcontainers chooses
host ports, waits for readiness, and removes containers and the network at
the end, including after failures. The built service image remains available.

Build only, or choose a different local image tag:

```sh
make image-build
make test-e2e IMAGE=obs-ext-proc:local
make test-e2e E2E_PACKAGES=./e2e/prometheus
make test-e2e E2E_PACKAGES=./e2e/loki
make test-e2e E2E_PACKAGES=./e2e/alertmanager
```

The image runs a static binary as UID 65532 and includes CA certificates
for HTTPS upstream lookups. Its build context includes only Go source and
module files. Runtime policy configuration is supplied separately.

Docker must be running. The first run downloads the pinned images and Go
dependencies. The suite uses the `integration` build tag, so ordinary
`make test` and `make test-race` remain independent of Docker. The existing
`make test-integration` target is an alias for `make test-e2e`.

## Browser playground

Run the shared Alertmanager UI with OIDC login and separate tenant hostnames:

```sh
make playground-up
```

Open https://prod-west.127.0.0.1.nip.io:8443 and sign in as Alice, or
https://staging.127.0.0.1.nip.io:8443 and sign in as Bob. Both hosts use one
Alertmanager with tenant label policies. See [playground/README.md](playground/README.md)
for certificate setup, sample data, reset commands, and browser-session tests.
Jaeger is available at http://127.0.0.1:16686; select the
`envoy` or `obs-ext-proc` service to inspect linked request, filter, and
policy processing spans.

## Run

Use Go 1.26 or later and Make. Use the latest patch release for your Go
version; `make vuln` checks the selected toolchain as well as application
dependencies.

```sh
make build
./bin/obs-ext-proc -api-config=example.api.yaml
```

Omit `-api-config` to run in pass-through mode.

| Flag | Default | Purpose |
| --- | --- | --- |
| `-api-config` | empty | Tenant policy YAML; empty enables pass-through |
| `-grpc-addr` | `:9000` | Plaintext gRPC listen address |
| `-http-addr` | `:8080` | HTTP probes and metrics listen address |
| `-log-level` | `info` | Minimum level: debug, info, warn, error |
| `-otlp-endpoint` | empty | OTLP/gRPC endpoint URL; empty disables tracing |

Use different ports when the defaults are already in use:

```sh
./bin/obs-ext-proc -grpc-addr=:9001 -http-addr=:8081
```

The HTTP server provides these endpoints:

- `GET /livez`: Returns HTTP 200 while the HTTP server runs.
- `GET /readyz`: Returns HTTP 200 when the service is ready and HTTP 503
  before serving or during shutdown.
- `GET /metrics`: Exposes Go and process metrics, policy evaluations and
  duration, and direct Alertmanager ownership lookup duration and outcomes.

Application metrics cover processing details that Envoy cannot observe:

| Metric | Labels | Purpose |
| --- | --- | --- |
| `ext_proc_policy_evaluations_total` | `tenant`, `policy`, `outcome` | Policy executions, including nonmatches and failures. |
| `ext_proc_policy_duration_seconds` | `tenant`, `policy` | Time spent evaluating and applying each policy. |
| `ext_proc_alertmanager_lookup_duration_seconds` | `outcome` | Time spent in direct silence ownership checks; histogram counts give lookup totals. |

Policy outcomes are `applied`, `not_matched`, `evaluation_error`,
`attribute_error`, `matcher_error`, or `jwt_error`. Lookup outcomes are
`owned`, `foreign`, `not_found`, `invalid_id`, `timeout`, or `error`.
Tenant and policy labels come from configuration. Metric labels never
contain query text, request paths, resource IDs, or resolved matcher values.
The previous `ext_proc_streams_total` and `ext_proc_messages_total` counters
have been removed. Use Envoy's ext_proc, HTTP, and cluster statistics for
stream/message counts, transport failures, HTTP statuses, and overall latency.
See [Envoy's ext_proc statistics](https://www.envoyproxy.io/docs/envoy/v1.39.4/configuration/http/http_filters/ext_proc_filter#statistics).

Logs use slog structured text on stderr. Startup and shutdown are info;
routine processing, policy results, expected client rejections, and ownership
lookups are debug. Server rejections are error; malformed verified JWT
metadata and unexpected gRPC stream failures are warning. Normal Envoy
stream cancellation stays at debug.
Logs include configured tenant names and trace/span IDs when available.
Logs omit query text, headers, bodies, and identity metadata.
Tracing is optional; `-otlp-endpoint=http://collector:4317` enables plaintext
OTLP/gRPC, while an HTTPS endpoint enables TLS. Spans preserve incoming
W3C trace context and describe processing stages, mutation outcomes, and
silence ownership lookups. Each `prometheus.rewrite_query` span contains
ordered `prometheus.policy.<name>` children with these attributes:

- `tenant.name`, `policy.name`, `policy.index` (zero-based), and `policy.mode`.
- `policy.evaluated`, `policy.matched` when a Boolean result is available,
  and `policy.outcome`. Evaluation errors are distinct from nonmatches.
- `promql.before`, `promql.after`, and `promql.changed` for that step.
- `prometheus.enforced_labels` and `prometheus.selectors` counts.

Loki uses `loki.rewrite_query` and `loki.policy.<name>` spans, with the same
policy attributes, `logql.before`, `logql.after`, `logql.changed`,
`loki.enforced_labels`, and `loki.selectors`. Policy metrics use the existing
tenant, policy name, and outcome labels; use distinct names across APIs
when separate policy metrics are needed.

PromQL and LogQL snapshots include caller and resolved matcher values as part of the
query. JWT payloads, request headers, and separate identity metadata are not
exported. A nonmatch retains the same before/after query; a failure records
the unchanged input and stops the pipeline. Requests with unsampled parents
remain unsampled. Alertmanager spans retain label counts and ownership
outcomes without recording alert or silence contents.
SIGINT and SIGTERM stop readiness and allow up to five seconds for active
streams to finish. The server then forces remaining gRPC streams to stop.

## Checks

```sh
make lint
make test-race
make test-fuzz
make vuln
make test-e2e
make test-playground
make build
```

Tests cover all six stages over gRPC, repeated body chunks, stream closure,
observability mode, unsupported requests, metrics, probes, and shutdown.
API tests cover strict decoding, validation, nested metadata keys, and
YAML round trips. Tests also cover tenant filtering, alert and silence
writes, escaping, malformed requests, body limits, and missing attributes.
Alertmanager package tests cover ownership matchers, missing labels, foreign
namespaces, backend responses, redirects, and lookup timeouts. Processor tests
also cover validation, lookup triggering, and request state. These tests
construct backend configuration and label policies directly, without decoding
server configuration. The ext_proc tests use stub processors to cover
selection, metadata conversion, Envoy mutations, and rejection mapping.
The binary has a test for configuration and wiring.
Unit tests do not require Envoy, Alertmanager, Prometheus, or Loki.
The E2E suites use Docker for Envoy, real Alertmanager, Prometheus, and Loki
backends, and a mock OAuth server. The browser and tracing checks run
separately with `make test-playground`.

GitHub Actions runs lint, race tests, the binary build, vulnerability checks,
and fuzzing on pull requests and pushes to `main`. Separate jobs run the three
backend E2E suites and the playground checks with Docker. Actions have
read-only repository permissions and are pinned to commit hashes.

Fuzz tests check policy configuration round trips, Alertmanager label and
matcher enforcement, and Prometheus and Loki query and form transformations. Seed
cases also run under ordinary `make test`. Run each target for longer with:

```sh
make test-fuzz FUZZ_TIME=1m FUZZ_PARALLEL=2
```

Fuzz failures are saved in the affected package's `testdata/fuzz` directory
for reproduction and regression coverage. CI uploads these files as an
artifact when fuzzing fails.

[protocol]:
  https://www.envoyproxy.io/docs/envoy/v1.39.4/api-v3/service/ext_proc/v3/external_processor.proto
