# Prometheus label policies with CEL

The service implements the Prometheus and CEL policy API described here,
alongside Alertmanager label policies and `path_prefixes`. Gateway service
attachment and the normalized attribute metadata bridge remain integration
work for the gateway.

JWT and attribute metadata sources are declared globally. Each tenant
declares its ordered processing policies. The global attribute
source identifies the tenant already selected and authorized by the gateway,
using the current API's tenant selection model. CEL selects which policies
apply, and each matching policy transforms the current query before passing
it to the next policy.

## Responsibilities

| Component  | Responsibility                                                                                      |
|------------|-----------------------------------------------------------------------------------------------------|
| Gateway    | Authenticate the request, expose approved routes, select the backend, and forward trusted metadata. |
| Authz      | Decide whether the subject may perform the requested operation for the tenant.                      |
| ext_proc   | Evaluate the tenant's processing policies and enforce the resulting labels in PromQL.               |
| Prometheus | Evaluate the rewritten query.                                                                       |

```text
Client -> Envoy authentication -> authorization -> ext_proc -> Prometheus
```

CEL selects which policies apply. Each Prometheus policy injects a structured
list of label matchers supporting `=`, `!=`, `=~`, and `!~` from the first
implementation. Matcher values use the existing `value` and `from_attribute`
source forms. CEL returns a Boolean; it does not construct PromQL strings.

## Concrete policy configuration

```yaml
data_sources:
  jwt:
    namespace: envoy.filters.http.jwt_authn
  attributes:
    namespace: auth_gateway.ext_proc
    key: attributes
    tenant: tenant_id

alertmanager:
  upstream: http://alertmanager.observability.svc:9093

tenants:
  - name: prod-west
    prometheus:
      path_prefixes: [/metrics]
      policies:
        - name: tenant-scope
          match: 'true'
          mode: replace
          matchers:
            - name: tenant
              operator: "="
              value: prod-west
            - name: namespace
              operator: "="
              from_attribute: namespace

        - name: environment-scope
          match: 'attributes.environment != "all"'
          mode: append
          matchers:
            - name: environment
              operator: "="
              from_attribute: environment

    alertmanager:
      path_prefixes: ["", /alertmanager]
      labels:
        - name: tenant
          value: prod-west
        - name: namespace
          from_attribute: namespace
        - name: environment
          value: production

  - name: staging
    prometheus:
      policies:
        - name: staging-scope
          match: 'true'
          mode: replace
          matchers:
            - name: tenant
              operator: "="
              value: staging
            - name: namespace
              operator: "="
              from_attribute: namespace
            - name: environment
              operator: "="
              value: staging

    alertmanager:
      labels:
        - name: tenant
          value: staging
        - name: namespace
          from_attribute: namespace
        - name: environment
          value: staging
```

The global JWT source reads the native Envoy JWT filter's metadata namespace.
The metadata adapter unwraps the verified payload from its provider key and
exposes that one claims object as `jwt`, preserving nested objects, lists,
and other claim types. Provider names stay inside the metadata adapter.

The global attribute source reads a normalized object from the proposed
gateway metadata bridge. The gateway can map different issuer claim layouts
to the same attribute names before invoking ext_proc. All tenants consume
that shared input contract. The field named by
`data_sources.attributes.tenant` selects the tenant by exact string name.
The CEL view preserves nested objects, lists, and scalar values;
tenant selection, matcher values, and Alertmanager label bindings still
consume strings.

For Prometheus, `prod-west` first runs an unconditional policy that replaces
the query's tenant and namespace matchers with configured equality matchers.
Its next policy appends an environment matcher unless the verified
`environment` attribute is `all`. That value is an example identity
convention, not a special value built into the processor. Both policies are
ordinary steps in the same ordered pipeline.

The `staging` tenant always receives its three configured constraints and
does not need conditional policies. Its omitted prefixes use the standard
Prometheus and Alertmanager API paths.

The gateway owns backend routing. Query rewriting needs no Prometheus
`upstream` setting or backend lookup. Existing Alertmanager policies can
coexist with this configuration; their ownership lookups still use the
configured Alertmanager upstream.

## Matcher outputs

Prometheus matcher actions live in `prometheus.policies[].matchers`. There
is no separate base-matcher block. An unconditional policy uses
`match: 'true'`. Each matcher entry has a label
`name`, an explicit `operator`, and exactly one of `value` or `from_attribute`.
Support all four operators in the initial implementation:

| Operator | Meaning |
| --- | --- |
| `=` | Equal to the resolved string |
| `!=` | Not equal to the resolved string |
| `=~` | Match the resolved regular expression |
| `!~` | Do not match the resolved regular expression |

For example, this policy injects several matchers, including several for
the same label:

```yaml
policies:
  - name: replica-scope
    match: 'attributes.namespace == "payments"'
    mode: append
    matchers:
      - name: environment
        operator: "=~"
        value: production|staging
      - name: replica
        operator: "=~"
        value: rep.*
      - name: replica
        operator: "!="
        value: rep-a
      - name: replica
        operator: "!~"
        value: rep-test.*
```

The selected policy contributes these constraints to each vector selector:

```promql
{environment=~"production|staging",replica=~"rep.*",replica!="rep-a",replica!~"rep-test.*"}
```

Use a list of matchers, never a map keyed only by label name. Repeated label
names are valid. Each step preserves or replaces existing matchers according
to its mode, without tracking their origin. All matchers remaining on a
selector must hold together. Regex matching is fully anchored, and matchers that
accept an empty string also accept a missing label. Preserve these native
[Prometheus semantics](https://prometheus.io/docs/prometheus/latest/querying/basics/#instant-vector-selectors),
including negative matchers and explicit empty string operands such as
`replica!=""`.

Matcher values are strings and may be empty; an absent source is different
from a present empty string. For `=~` and `!~`, the resolved string is a regex
pattern. Validate literal patterns at startup and patterns from attributes
after resolution, before returning a mutation. Construct and serialize
matchers with the Prometheus matcher implementation, without concatenating
values into PromQL source.

The Prometheus matcher API is distinct from Alertmanager bindings. Existing Alertmanager
`labels` remain equality bindings with their current validation and write
semantics. Regex and negative matcher injection into Prometheus queries do
not change how alert label maps or silence ownership checks work.

## Tenant selection and ownership

Tenant selection uses the current global `data_sources.attributes`
declaration. Read the configured metadata object and use its `tenant` field
mapping to select the gateway's authorized tenant before loading policies.
For the example, that mapping reads `attributes.tenant_id`.

The JWT metadata location is also global, while each policy's CEL expression
selects the issuer and claims it matches. The gateway decides which issuers
may authenticate for each route.

For example, the metadata for a production request could contain:

```yaml
metadata_context:
  filter_metadata:
    auth_gateway.ext_proc:
      attributes:
        tenant_id: prod-west
        namespace: payments
        environment: production
    envoy.filters.http.jwt_authn:
      internal-sso:
        iss: https://sso.example.com/realms/observability
        tenant_id: prod-west
        namespace: payments
        environment: production
```

`auth_gateway.ext_proc` is a proposed gateway metadata namespace; the current
gateway does not emit it. The `tenant_id` attribute comes from the selected,
authorized gateway access entry, and the other attributes come from its
approved sources. Do not select a tenant from an unchecked header, host, or
unverified token. Gateway attachment must arrange for this metadata to reach
the processor.

Once selected, only that tenant's policies are evaluated
against the shared attribute inputs and verified JWT claims. Policy names
are local to each tenant. The example's `tenant-scope` policy supplies its
configured tenant name as a literal matcher value.

The nesting supports tenant-specific configuration. For tenant self-service,
the platform retains control of tenant selection, approved identity sources,
and who may configure each tenant's policy list. The processor executes that
list as configured, without a separate layer of protected constraints.
The final matcher scope follows from the complete ordered configuration.

## What CEL receives

Declare exactly these three root variables in the CEL environment:

| Variable | Type | Meaning |
| --- | --- | --- |
| `jwt` | `map(string, dyn)` | Verified JWT claims, including nested objects and lists; an empty map when no JWT is present. |
| `attributes` | `map(string, dyn)` | Normalized values from the global attribute source, including nested objects and lists. |
| `envoy` | `map(string, dyn)` | Available native Envoy properties forwarded to ext_proc, grouped under names such as `request`, `connection`, and `source`. |

Policy authors use CEL's native dot notation to access nested values:

```cel
jwt.realm_access.roles
attributes.organization.id
envoy.request.method
envoy.connection.requested_server_name
```

The input adapter binds these objects once per request. JWT provider keys and
metadata namespaces stay inside the adapter. Use `jwt` as the single claims
root, without a `token` alias. Envoy request properties live under
`envoy.request`; there is no separate top-level `request` variable.
All policies receive the same request inputs. CEL conditions do not inspect
the PromQL query or prior policy results in this design; each action operates
on the current query independently of its rewrite history.

Query-aware CEL matching is outside the initial scope. Do not expose a
dedicated query-text binding, parsed query objects, `query` or `selector`
variables, or PromQL-specific helper functions. Each policy evaluates its
CEL condition once per request, rather than separately for each selector.
On a match, its action applies uniformly to every vector selector in the
current query.

Use bracket notation for literal keys containing dots, slashes, or other
characters that cannot be accessed as identifiers:

```cel
jwt["https://example.com/roles"]
attributes["service.name"]
```

For example, the CEL inputs could contain:

```yaml
jwt:
  iss: https://sso.example.com/realms/observability
  realm_access:
    roles: [production-reader]

attributes:
  tenant_id: prod-west
  namespace: payments
  environment: production
  organization:
    id: platform

envoy:
  request:
    method: GET
    url_path: /metrics/api/v1/query
    host: metrics.example.com
  connection:
    requested_server_name: metrics.example.com
  source:
    address: 192.0.2.10
```

The earlier `attributes.environment != "all"` expression evaluates to `true`,
producing these constraints:

```yaml
tenant: prod-west
namespace: payments
environment: production
```

If the verified `environment` is `all`, the expression evaluates to `false`.
The earlier tenant-scope policy's output is unchanged by that nonmatch.
If `environment` is absent, evaluation fails and the request is rejected;
an evaluation error is never treated as `false`.

CEL supports structured attribute access. The existing `tenant` source field and
`from_attribute` bindings still name literal top-level fields and require
string values. For example, `from_attribute: organization.id` names
a literal key containing a dot; it does not traverse `organization.id`.
Nested attribute values can be inspected in CEL without changing value
binding syntax.

Guard optional keys with `has(...)`, including optional parent objects before
accessing their children. A missing key is absent, not an empty string or a
false value. An unguarded missing key or an invalid value type produces an
evaluation error.

Expressions must return a Boolean. Compile and type-check them once at
startup, then evaluate the compiled programs with a bounded cost per request.
This follows CEL's [compile once, evaluate many model](https://cel.dev/overview/cel-overview).

## CEL package boundary

Keep CEL compilation and evaluation in the dedicated package
`internal/pkg/expression`. Its API accepts expressions and plain Go input
objects, compiles reusable programs, and evaluates each program to a Boolean
or an error. The package owns Boolean result checking and evaluation cost
limits. It can serve policies for Prometheus, Alertmanager, or other resources.

Keep these responsibilities outside the CEL package:

- Envoy protobufs, gRPC streams, metadata extraction, and JWT provider-key
  unwrapping. The Envoy adapter supplies plain Go objects for the `jwt`,
  `attributes`, and `envoy` roots; the `envoy` name is an input binding, not
  a dependency on Envoy libraries.
- Tenant selection, YAML decoding, policy composition, matcher construction,
  label bindings, regex validation, and resource-specific validation.
- PromQL parsing, Alertmanager operations, request mutation, HTTP status
  mapping, and backend access.

The CEL package must not import Envoy, Prometheus, Alertmanager, or processor
packages. Resource handlers call it to evaluate predicates and decide how
to apply the results. Adding another resource must not require changing
the evaluator to understand that resource's API or actions.

Test the package directly with ordinary Go unit tests and plain input
objects. These tests must run without Docker, an Envoy setup, a gRPC stream,
or an observability backend. Keep any fixtures in the package's `testdata`
directory and include its tests in the normal `make test` target.

## Matching native Envoy attributes

Expose Envoy's native request and connection properties through `envoy`.
These come from `ProcessingRequest.attributes`, independently of the
normalized attribute and JWT inputs in `metadata_context`. There is no
additional `data_sources.envoy` metadata declaration.

The gateway selects which properties Envoy sends using `request_attributes`
in its ext_proc filter configuration. For example, this fragment supplies
the properties used in the CEL input example:

```yaml
request_attributes:
  - request.method
  - request.url_path
  - request.host
  - connection.requested_server_name
  - source.address
```

Envoy populates the selected properties in the processing request. The adapter
presents their property groups under `envoy`, preserving the forwarded value
types. Only properties that were requested and are available at the request
headers stage can be used for these policies. Response properties and
upstream connection details are not available for this request-time match.
See Envoy's [ext_proc configuration](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/filters/http/ext_proc/v3/ext_proc.proto#extensions-filters-http-ext-proc-v3-externalprocessor)
and [attribute reference](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/advanced/attributes).

Keep Envoy's property names: `envoy.request.url_path` excludes the query
string, and `envoy.connection.requested_server_name` is the downstream TLS
SNI. These describe the request as seen by ext_proc, before its mutations;
the API mount prefix remains part of the path.

A policy inside `tenants[].prometheus` can combine all three inputs:

```yaml
policies:
  - name: production-query-readers
    match: >-
      has(jwt.iss) &&
      jwt.iss == "https://sso.example.com/realms/observability" &&
      envoy.request.method == "GET" &&
      envoy.request.url_path.startsWith("/metrics/") &&
      attributes.environment == "production"
    matchers:
      - name: environment
        operator: "="
        value: production
```

This is another alternative to the earlier `environment-scope` policy. It
appends a production matcher when the expression matches, leaving matchers
on other labels unchanged.

Request properties such as method, host, and path describe caller input.
Policy authors choose which inputs activate each transformation. The
gateway continues to own authorization and endpoint exposure.

## Matching verified JWT claims

Use `attributes` for normalized values from the global attribute source.
Use `jwt` for predicates that need a complete payload, such as
issuer-specific roles, group membership, nested claims, or Boolean claims.

For example, a verified payload might contain:

```yaml
iss: https://sso.example.com/realms/observability
tenant_id: prod-west
namespace: payments
realm_access:
  roles: [production-reader]
```

Inside `tenants[].prometheus`, these policies support two potential issuers
with different role and group layouts:

```yaml
policies:
  - name: internal-production-readers
    match: >-
      has(jwt.iss) &&
      jwt.iss == "https://sso.example.com/realms/observability" &&
      has(jwt.realm_access) &&
      has(jwt.realm_access.roles) &&
      "production-reader" in jwt.realm_access.roles
    matchers:
      - name: environment
        operator: "="
        value: production

  - name: partner-production-readers
    match: >-
      has(jwt.iss) &&
      jwt.iss == "https://login.partner.example.com/" &&
      has(jwt.groups) &&
      "metrics-production" in jwt.groups
    matchers:
      - name: environment
        operator: "="
        value: production
```

These are alternatives to the earlier `environment-scope` policy. They
append a matcher selected by the verified token's role or group claim.
A nonmatch leaves the current query unchanged. Authz decides whether the
subject may access the endpoint.

The gateway reads one bearer token and accepts one of the route's configured
JWT issuers. Its provider bindings use distinct issuers. The processor's
metadata contract therefore expects one verified payload per request and
exposes a single `jwt` object.

The gateway forwards the payload under the verifying provider's metadata key.
The adapter reads that object from the configured namespace; ext_proc does
not decode an Authorization header to populate `jwt`.

The issuer comparison is part of the CEL expression, alongside the claim
checks. There is no separate `issuer` field or issuer dispatch step in the
policy API. Each policy is one Boolean expression over the request context.
The examples match one verified issuer and its role or group layout.

Comparing `jwt.iss` selects an already verified identity. The gateway owns
signature, issuer, audience, and expiry validation. Naming an issuer in CEL
does not add it to the gateway's trusted issuers.

An API-key or mTLS request can use attribute-only policies. Without a verified
JWT, bind `jwt` to an empty map. The `has(jwt.iss)` guard makes the example
expressions return false for those requests. Guards on optional claims cover
issuer-specific claim layouts. Malformed verified payloads produce HTTP 403
for matched requests that use JWT policies.

Make the global JWT source optional when no policy uses it. Reject policies
that reference `jwt` without a configured source. Issuer and claim selection
remain entirely within CEL, so a policy can combine them with attributes or
request context in one expression.

## Query transformation

For the attributes above, an incoming query could be:

```promql
sum(rate(http_requests_total{job="api",tenant=~".*"}[5m]))
```

After the example's ordered `tenant-scope` and `environment-scope` policies,
the processor produces the equivalent of:

```promql
sum(rate(http_requests_total{job="api",tenant="prod-west",namespace="payments",environment="production"}[5m]))
```

Parse the query into a PromQL AST and enforce the matchers on every vector
selector, including selectors inside functions, binary expressions, and
subqueries. Use the PromQL parser and matcher constructors to serialize
operators and values.

Inject the resolved matchers into every vector selector, retaining their
operators and values. Several matchers for one label must remain distinct;
they cannot be reduced to one resolved equality value. Apply each matching
policy's mode to the current query. Existing Alertmanager replacement
semantics are unchanged.

These labels constrain data selection. Aggregations can still remove labels
from the returned results.

Complex expressions use the same transformation rule. For example, a
matching policy appending `tenant="west"` transforms:

```promql
sum(rate(errors_total[5m])) / sum(rate(requests_total[5m]))
```

into:

```promql
sum(rate(errors_total{tenant="west"}[5m])) / sum(rate(requests_total{tenant="west"}[5m]))
```

Both selectors are transformed. Preserve arithmetic operators, functions,
aggregation clauses, range durations, offsets, and vector-matching clauses
in the AST. Prometheus evaluates the final expression; the processor does
not evaluate its maths or infer a query-wide label set. CEL matching does
not depend on whether any or all selectors already contain a given matcher.

The first implementation should reject `info()` until it can scope that
function's implicit info-series reads as well as explicit selectors. The
[Prometheus function reference](https://prometheus.io/docs/prometheus/latest/querying/functions/#info)
describes its optional selector and implicit `target_info` selection.

## Ordered policy execution

Evaluate a request in this order:

1. Read the global attribute object and resolve the authorized tenant using
   `data_sources.attributes.tenant`.
2. Select that tenant's Prometheus configuration.
3. Match a supported method and API path using that tenant's path prefix.
4. Bind `jwt` from the verified payload in the global metadata source when
   needed, reuse the shared `attributes` object from tenant selection, and
   bind `envoy` from the forwarded native properties.
5. Parse the incoming query into the current PromQL AST.
6. Visit policies in their declared order. For each policy, evaluate its CEL
   condition against the fixed request inputs. On a match, resolve that
   policy's matcher values and transform the current query using its mode.
   Pass the resulting query to the next policy. On a nonmatch, pass the
   current query through unchanged.
7. Serialize the final query and return its mutation to Envoy.

Each policy is an independent transformation with the same contract:
current query plus fixed request inputs in, updated query or an error out.
It does not know which earlier policies matched, which matchers came from
the caller, or whether the query was previously rewritten. CEL still
returns only a Boolean; the Prometheus runner owns query transformation.

Use a policy-level `mode`, defaulting to `append`:

| Mode | Effect on each selector in the current query |
| --- | --- |
| `append` | Retain its matchers and add this policy's matchers. |
| `replace` | Remove all existing matchers for label names supplied by this policy, then add all of this policy's matchers. Leave other label names unchanged. |

Replacement applies equally to caller matchers and matchers inserted by
earlier policies. Collect the label names to replace before adding the
policy's complete matcher list, so repeated names within one policy all
survive. There are no protected base matchers, accumulated constraints,
or final reinjection step. An unconditional policy is an ordinary policy.
A later replacement can also replace an earlier tenant matcher; policy
authors control the final scope through the ordered configuration.

For example, suppose both policies match:

| Step | Current selector |
| --- | --- |
| Input | `requests_total{replica!="rep-a"}` |
| Append `replica=~"rep.*"` | `requests_total{replica!="rep-a",replica=~"rep.*"}` |
| Replace `replica` with `replica="rep-b"` | `requests_total{replica="rep-b"}` |

The next policy receives the last row as its input. It needs no rewrite
history to apply its own append or replace action. Reordering these steps
can change the result. If no policy matches, the query remains unchanged.
Evaluate every policy; a match does not stop the pipeline.

Deduplicate only identical `(name, operator, resolved value)` triples.
Repeated names with different operators or values remain distinct until
an explicit replacement removes them. Do not reject a query merely because
its valid matchers are contradictory: Prometheus evaluates the conjunction,
and an impossible selector contributes no series. This avoids regex
intersection analysis or cross-policy conflict detection. Invalid regex
syntax and evaluation errors still reject the request.

Parse once and transform the current AST at each step; the implementation
need not serialize and reparse between policies. Each step is logically a
query-to-query transformation. Resolve matcher values only for a matching
policy. If any step fails, reject the request without forwarding an
intermediate query or continuing with later policies.

An unknown tenant, an unconfigured API, or an unsupported method/path passes
through unchanged. The forwarding proxy owns authorization and exposure of
those endpoints, as it does today.

## Initial endpoint support

Start with these [Prometheus query endpoints](https://prometheus.io/docs/prometheus/latest/querying/api/#expression-queries):

| Methods | API path | Rewritten input |
| --- | --- | --- |
| GET, POST | `/api/v1/query` | `query` parameter |
| GET, POST | `/api/v1/query_range` | `query` parameter |

GET requests carry the query in the URL. POST requests can carry parameters
in an `application/x-www-form-urlencoded` body. Resolve exactly one nonempty
`query` across the URL and form body; reject duplicate parameters instead of
depending on which occurrence the backend chooses. Preserve the other
parameters, including time bounds, step, and timeout.

Matched POST bodies use Envoy's `BUFFERED` mode and the existing 1 MiB limit.
Update the content length after a body mutation. Return the mutated URL path
for URL parameters and the mutated body for form parameters.

Series, label discovery, exemplars, remote read/write, and administrative
endpoints are outside the initial scope. The gateway should initially expose
only the supported query routes for this protected API.

## Optional API path prefixes and gateway attachment

Use `path_prefixes` under each tenant's API policy. It is implemented for
Alertmanager and Prometheus with the same behavior. The optional
list defaults to `[""]` and identifies mounts visible to ext_proc before any
router rewrite. One processor can serve several mounts of the same backend.

| API | Omitted or `[""]` | Example prefix list | Matching external paths |
| --- | --- | --- | --- |
| Prometheus | `/api/v1/query` | `["", "/metrics"]` | `/api/v1/query` and `/metrics/api/v1/query` |
| Alertmanager | `/api/v2/alerts` | `["", "/alertmanager"]` | `/api/v2/alerts` and `/alertmanager/api/v2/alerts` |

The setting applies consistently to every supported operation of that API.
For Alertmanager, this includes list filters, submitted alerts, silence
creation and updates, and individual silence reads and expiration. For
example, `/alertmanager/api/v2/silence/<id>` identifies the same ownership operation
as `/api/v2/silence/<id>` with the default prefix.

Use a prefix only to derive the API path for operation matching and resource
ID extraction. Preserve the original external path when returning a query
mutation; the gateway's route rewrite still selects the upstream path.
CEL continues to see the actual external request path through
`envoy.request.url_path`.

Prefix matching respects path segment boundaries: `/alertmanager` does not
match `/alertmanager-other`. Only listed mounts are enabled; include `""`
explicitly when root access is also needed. Unsupported methods and paths
continue to pass through unchanged. Every matched mount uses the same tenant
policy, and the original external path is preserved.

Require a nonempty list of unique prefixes. Each entry is either `""` or a
literal absolute path without trailing slash, dot segments, percent escapes,
whitespace, backslash, query, or fragment. Use `""` for the root mount.

The frontend prefix does not alter `alertmanager.upstream`. Ownership
lookups use only that configured backend URL, including its own base path
if present. The processor must not prepend the frontend prefix to backend
lookups or derive their destination from request headers.

This keeps prefix handling inside the API processor. The gateway integration
does not need a separate canonical-path hint for this purpose.

For example, this API fragment uses existing gateway route fields:

```yaml
apis:
  - name: prometheus-query
    upstream:
      address: thanos-query.observability.svc.cluster.local
      port: 9090
    routes:
      - methods: [GET, POST]
        path: {exact: /metrics/api/v1/query}
        rewrite: {path: /api/v1/query}
      - methods: [GET, POST]
        path: {exact: /metrics/api/v1/query_range}
        rewrite: {path: /api/v1/query_range}
```

Attach ext_proc after authorization and before the router, with request
headers enabled, buffered request bodies, and response processing disabled.
Forward the global attribute and JWT namespaces, configure `request_attributes`
for the native properties used by CEL policies, and retain the selected
route when mutating query parameters. The gateway needs
a new service/attachment API and tenant metadata bridge to generate this
filter; its current `processing.request_headers` setting only configures
header mappings.

## Validation and failures

- Require a nonempty ordered policy list for each Prometheus tenant.
- Validate the global attribute source, its tenant field mapping, and the
  global JWT namespace.
- Require a configured JWT source for policies that reference `jwt`.
- Use the same optional `path_prefixes` field, `[""]` default, validation,
  and matching semantics for both APIs.
- Require unique policy names within each tenant and nonempty policy matcher
  lists. Different tenants can reuse the same policy name.
- Accept only `append` or `replace` policy modes; omitted mode means `append`.
- Require a label name, an operator from `=`, `!=`, `=~`, or `!~`, and exactly
  one of `value` or `from_attribute` for each Prometheus matcher. Repeated
  label names are allowed. Keep the existing Alertmanager label API.
- Validate Prometheus label names and literal regex patterns, and compile
  Boolean CEL expressions before opening listeners. Invalid configuration
  prevents startup. Reject expressions referring to undeclared inputs such
  as `query` or `selector`.
- Allow explicit empty string matcher values. Extend strict YAML decoding
  only for those values; retain the existing Alertmanager validation.
- Reject missing or non-string attribute-backed matcher values with HTTP
  403. A present empty string is a valid matcher operand. Keep existing
  tenant selection and Alertmanager nonempty label requirements.
- Validate attribute-backed regex patterns before returning a mutation.
  Reject invalid resolved patterns, CEL evaluation errors, or cost exhaustion
  with HTTP 500 and a generic client message. Contradictory valid matchers
  are evaluated by Prometheus, rather than treated as policy failures.
- Reject malformed queries and duplicate `query` parameters with HTTP 400.
- Reject unsupported body encodings or media types on matched writes with
  HTTP 415, and oversized bodies with HTTP 413.
- Complete policy evaluation and query validation before returning a mutation.

Keep the current global attributes-based tenant selection and add the
optional global JWT source. Tenant entries do not declare data sources.
Apply source resolution consistently to Prometheus and Alertmanager handlers.
Generalize validation so a tenant can configure either API or both. A
Prometheus-only configuration must not require an Alertmanager upstream.
Keep strict YAML decoding; accept only implemented fields when this proposal
is built.

## Verification

Unit-test the CEL package independently using plain Go inputs. Cover
compilation, Boolean result validation, repeated evaluation with different
inputs, bounded cost, evaluation errors, nested JWT claims and attributes,
lists, absent keys, issuer comparisons, literal dotted keys, and bracket
access. Verify that the only CEL roots are `jwt`, `attributes`, and `envoy`,
with no provider names exposed to policy authors. Verify that query and
selector bindings are unavailable at compile time.

Test matcher resolution, policy composition, and PromQL rewriting outside
the CEL package. Cover all four operators from the initial implementation,
repeated label names within one policy and across matching policies, exact
triple deduplication, declared policy order, append and replace modes, empty
and absent label semantics, regex anchoring, and invalid literal and resolved
patterns. Cover
string-only tenant and value resolution, multiple selectors, subqueries,
caller matchers, contradictory conjunctions, scalar-only expressions,
and matcher value escaping. Test configuration
rejection of JWT-dependent policies without a configured claims source.
Verify that a matching policy transforms every selector in expressions
with multiple vectors and preserves surrounding arithmetic, aggregation,
and vector-matching syntax. Keep these tests in the Prometheus package.
Verify that replacement removes earlier injected matchers, that repeated
names within a replacement policy survive, and that each step behaves the
same for identical inputs regardless of their origin. Cover nonmatches,
no matching policies, unchanged CEL request inputs across steps, and errors
that stop the pipeline without forwarding an intermediate result.

Test the Envoy adapter separately from CEL evaluation and resource processing.
Verify requests from each allowed issuer using the single `jwt` binding,
provider-key unwrapping, and requests with no JWT. Verify that issuer and
presence checks make the example expressions return false for other issuers
and absent claims. Verify that different issuers can provide the shared
attribute layout and that a request never evaluates another tenant's policies.
Verify native Envoy property adaptation, value types, request paths including
mount prefixes, TLS SNI, and missing or unavailable properties. Test guarded
nonmatches and rejection on unguarded evaluation errors.

Use Docker E2E tests with a real Prometheus server and its Go API client.
Seed distinguishable series for multiple tenants, namespaces, and environments.
Verify GET and POST query results, range queries, the `all` environment case,
missing attributes, malformed and duplicate parameters, and failure paths.
Exercise regex and negative matcher injection, multiple matching policies
constraining the same label, and caller matchers on those labels against real
series, including series with missing labels.
Confirm that unmatched requests pass through unchanged and rejected requests
do not reach Prometheus.
Configure Envoy to forward the selected request and connection properties,
and exercise policies that combine `envoy`, `attributes`, and `jwt` inputs.

For both APIs, cover omitted prefixes, explicit `[""]`, several configured
mounts, segment boundaries, and preservation of the original external path.
The Alertmanager E2E tests exercise root and prefixed gateways sharing one
processor and backend, including alert and silence operations. Unit tests
verify that ownership checks extract the correct ID and use the configured
backend base path independently of the frontend prefixes.

Trace each executed policy with its name, order, mode, evaluation outcome,
enforced label count, and before/after PromQL. Nonmatches keep the input
unchanged; failures record their input and stop the pipeline. Query snapshots
include matcher values. Keep query text out of logs and metrics, and keep
JWT payloads, request headers, and separate identity metadata out of all
telemetry. Log routine processing at debug and actionable failures at warning
or error. Application metrics cover policy internals and direct ownership
lookups; Envoy provides transport, request, and overall latency statistics.
