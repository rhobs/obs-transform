# obs-transform configuration

The [example policy](../example.api.yaml) defines an attributes source and
Prometheus, Loki, and Alertmanager policies. Set `-config-file` to load a
policy file once at startup. Invalid configuration prevents either listener
from opening. Adapt the metadata source to your deployment.

```yaml
data_sources:
  attributes:
    namespace: gateway.identity
    key: attributes
    tenant: tenant_id

alertmanager:
  upstream: http://alertmanager.observability.svc:9093

tenants:
  - name: team-a
    alertmanager:
      path_prefixes: ["", /alertmanager]
      policies:
        - name: tenant-scope
          match: 'true'
          mode: replace
          matchers:
            - name: tenant
              operator: "="
              from_attribute: tenant_id
            - name: namespace
              operator: "="
              from_attribute: namespace
            - name: environment
              operator: "="
              value: production
```

## Trusted attributes

The `data_sources.attributes` source selects one metadata object. It reads from
`ProcessingRequest.metadata_context.filter_metadata[namespace]` and uses
`key` to select the attributes object within that namespace. Use the
namespace and key populated by your gateway.
Configuration does not create or populate metadata.

`key` is one field name or a list of fields for nested objects. A string
such as `request.attributes` selects that literal field name. Use
`[request, attributes]` to select an `attributes` object inside a `request`
object. Paths do not index arrays or parse JSON strings.

The source's `tenant` setting names the field used to select a tenant by
exact name. Each label's `from_attribute` names a field in the same object.
These field names are literal keys, not dotted paths. No separate source
declaration is needed for each attribute. The source can be populated by your
authentication or authorization filters.

For example, the gateway can supply this dynamic metadata:

```yaml
gateway.identity:
  attributes:
    tenant_id: team-a
    namespace: payments
```

Deployments must arrange for the configured metadata to come from their
trusted authentication or authorization filters. The API selects inputs;
it does not authenticate the caller.

Each matcher declares an `operator` and exactly one literal `value` or
`from_attribute` field. Literal and resolved values are strings and may be empty.
Values are used unchanged, including whitespace. Quote numeric or Boolean
text, such as `value: "123"` or `value: "true"`; YAML numbers and Booleans
are rejected.

Configuration requires an attributes source with `namespace`, `key`, and
`tenant` settings and at least one tenant policy. Each tenant configures
Prometheus, Loki, Alertmanager, or a combination. Prometheus and Loki query
mounts must resolve to distinct paths. Alertmanager policies require a global
Alertmanager `upstream` URL and at least one matcher policy. Query-only
configurations need no upstream. Tenant names are unique across the file.
Repeated matcher label names are allowed. Names, namespaces,
field references, and path components must be nonempty and have no
surrounding whitespace or control characters. Attribute
values are supplied at request time and are not validated against a separate
configuration registry.

The top-level `alertmanager.upstream` is the trusted Alertmanager base URL
used for every tenant's silence ownership lookups. It can include a deployment
path prefix. It must use HTTP or HTTPS and have no embedded credentials,
query, or fragment. The processor never uses the incoming request host to
select this destination. This setting does not change the forwarding proxy's
upstream routing.

## API mount paths

Each backend policy's `path_prefixes` lists the frontend mounts that receive
its policies. Omit it to use the standard API paths at the root mount,
equivalent to `[""]`. For a root Alertmanager gateway and a CLI gateway
mounted at `/alertmanager`, use `["", "/alertmanager"]`. Both gateways can
share one processor and backend.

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

## Alertmanager policies

The request processor follows these rules:

- Apply a policy only when the tenant input resolves to an exact configured
  name. Missing, invalid, or unmatched tenant inputs pass through unchanged.
- Process only supported API, method, and path combinations. Everything else
  passes through unchanged.
- The forwarding proxy owns endpoint exposure and authorization. Global
  status/configuration APIs, receivers, and static assets pass through.
- Evaluate the ordered CEL policies using the same inputs, matcher bindings,
  and modes as Prometheus and Loki. Resolve bindings only for matching policies.
- `append`, the default, retains existing matchers; `replace` removes all
  existing matchers for the names supplied by that policy before adding its
  matchers. A nonmatch leaves the request unchanged.
- Alert writes require the resulting matchers to express one equality value
  per label name. Regex, negative, or conflicting equality matchers return `400`.

An Alertmanager policy applies to all these label-bearing operations:

| Request | Transformation |
| --- | --- |
| `GET/HEAD /api/v2/alerts` | Apply policies to the `filter` matchers. |
| `GET/HEAD /api/v2/alerts/groups` | Apply policies to the `filter` matchers. |
| `GET/HEAD /api/v2/silences` | Apply policies to the `filter` matchers. |
| `POST /api/v2/alerts` | Set labels on every alert in the request array. |
| `POST /api/v2/silences` | Check existing ownership for updates, then enforce matchers. |
| `GET/HEAD /api/v2/silence/{id}` | Check ownership before forwarding the read. |
| `DELETE /api/v2/silence/{id}` | Check ownership before forwarding expiration. |

For a matched silence read, expiration, or update, the processor first reads
the existing silence from `upstream`. Each effective policy matcher must
appear unchanged on the silence or be satisfied by an explicit equality
matcher for that label. Other matcher relationships are not inferred.
A missing or foreign silence returns `404`.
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
updates content length after changing JSON. Configure request size and
buffer limits in Envoy.

| Condition for a matched request | HTTP response |
| --- | --- |
| Missing or non-string matcher attribute | `403` |
| Malformed filters, invalid JSON, or unrepresentable alert labels | `400` |
| Missing JSON body | `400` |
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
in the [example policy](../example.api.yaml).
Each policy has a unique `name`, a Boolean CEL `match`,
an optional `mode` (default `append`), and a nonempty `matchers` list.
Matchers support `=`, `!=`, `=~`, and `!~`, with exactly one literal `value`
or string `from_attribute`. Empty string values and repeated label names
are valid. Literal regex patterns are checked at startup; attribute-backed
patterns are checked when a matching policy resolves them.

Every matching policy applies in order to every vector selector.
`append` preserves existing matchers;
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
from Envoy's JWT filter. Exactly one provider payload becomes `jwt`;
when no JWT is available, `jwt` is an empty map. Policies referencing `jwt`
require this source. Tokens are verified by the gateway, and ext_proc never decodes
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

Discovery also supports `GET` and `POST` on `/api/v1/labels` and
`/api/v1/series`, plus `GET /api/v1/label/<name>/values`. The same policies
apply to every `match[]` selector across URL and form parameters. Label
discovery synthesizes a selector when none is supplied and a policy matches;
series requests require at least one selector. Nonmatching policies preserve
the original parameters. Selectors must retain at least one matcher that
does not match the empty string.

POST bodies require `application/x-www-form-urlencoded`, no compression,
and Envoy `BUFFERED` mode. A bodyless POST may carry its query in the URL.
Envoy owns request size and buffer limits. Other parameters are
preserved, and body mutations update content length. Envoy must retain the
selected route when query parameters change.

Malformed queries, duplicate or missing query parameters, and `info()`
return `400`. Missing or non-string matcher attributes return `403`.
Unsupported body types or encodings return `415`.
CEL errors, cost exhaustion, invalid resolved regex patterns, and
incorrect POST body modes return generic `500` responses. Unknown tenants,
unconfigured APIs, and unsupported methods or paths pass through. The
gateway owns authorization and route exposure.

See [the design](prometheus-cel-policies.md) for the full policy contract.

## Loki query policies

Configure `tenants[].loki` with `path_prefixes` and ordered `policies`, as
shown in the [example policy](../example.api.yaml). CEL inputs, matcher bindings,
append/replace behavior, error handling, and form transport follow the
Prometheus policy contract above. For example, add this under a tenant to
scope its log queries:

```yaml
loki:
  policies:
    - name: team-logs
      match: 'true'
      mode: replace
      matchers:
        - name: tenant
          operator: "="
          from_attribute: tenant_id
        - name: namespace
          operator: "="
          from_attribute: namespace
```

Supported operations are `GET` and `POST` on `/loki/api/v1/query` and
`/loki/api/v1/query_range`, relative to each configured prefix. The default
is the root mount; `["", /logs]` also supports `/logs/loki/api/v1/query`
and `/logs/loki/api/v1/query_range`. Unrelated parameter bytes are preserved.

Loki policies apply to every stream selector, including selectors in
metric expressions and both binary operands.
Line filters, parsing stages, formatting, unwrap operations, aggregation,
and vector matching retain their query semantics. If no policy changes a
query, its original bytes are preserved. Rewritten queries are validated again.
Loki requires at least one matcher per selector that does not match the
empty string. Invalid queries, replacements that break this requirement,
and queries reaching the parser's 128 KiB limit return `400`.

Discovery supports `GET /loki/api/v1/labels` and
`GET /loki/api/v1/label/<name>/values`, using an optional `query` stream
selector. A matching policy supplies that selector when it is absent.
`GET` and `POST /loki/api/v1/series` require one or more `match[]` stream
selectors; every occurrence across the URL and form body receives the
matching policies. Discovery accepts stream selectors without pipelines
or metric expressions. Repeated `query` parameters are rejected.

Tail, ingestion, deletion, ruler, formatting, and administrative endpoints
pass through. Configure their exposure and
authorization in the forwarding proxy. No Loki upstream is needed because
query processing performs no backend lookups. This scopes indexed streams;
pipeline stages can still change labels displayed in query results.

The implementation follows the [Loki HTTP API](https://grafana.com/docs/loki/latest/reference/loki-http-api/)
and [LogQL documentation](https://grafana.com/docs/loki/latest/query/).

## Envoy integration

Place the ext_proc filter after the filters that establish trusted identity
and before the router. Configure its gRPC cluster with HTTP/2 support.
The default gRPC port is 9000.

This filter fragment uses the metadata namespace shown above:

```yaml
- name: envoy.filters.http.ext_proc
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor
    grpc_service:
      envoy_grpc:
        cluster_name: obs-transform
    failure_mode_allow: false
    message_timeout: 2s
    route_cache_action: RETAIN
    metadata_options:
      forwarding_namespaces:
        untyped: [gateway.identity]
    request_attributes:
      - request.method
      - request.url_path
      - request.host
      - source.address
      - connection.requested_server_name
    processing_mode:
      request_header_mode: SEND
      request_body_mode: BUFFERED
      response_header_mode: SKIP
      response_body_mode: NONE
      request_trailer_mode: SKIP
      response_trailer_mode: SKIP
```

Define the referenced cluster for your service address, for example:

```yaml
- name: obs-transform
  type: STRICT_DNS
  connect_timeout: 1s
  typed_extension_protocol_options:
    envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
      "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
      explicit_http_config:
        http2_protocol_options: {}
  load_assignment:
    cluster_name: obs-transform
    endpoints:
      - lb_endpoints:
          - endpoint:
              address:
                socket_address:
                  address: obs-transform
                  port_value: 9000
```

Forward any verified JWT metadata namespace used by policies as well.
Envoy owns authentication, endpoint exposure, routing, request sizes, and
buffer settings. The gRPC listener accepts trusted proxy metadata and is
intended to be reached by Envoy.

Observability mode does not enforce policies; keep it disabled when
applying tenant constraints. `FULL_DUPLEX_STREAMED` body processing is
unsupported.
