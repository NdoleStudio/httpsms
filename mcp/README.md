# httpSMS MCP Server

A standalone Model Context Protocol (MCP) server for httpSMS, deployed as its
own Cloud Run service and reachable at `https://mcp.httpsms.com/mcp`. It
implements MCP `2026-07-28` (with a temporary `2025-11-25` compatibility
path), authenticates users through existing Firebase accounts via OAuth 2.1,
and calls the httpSMS API (`api.httpsms.com`) on the user's behalf. It does
not access the httpSMS database directly and never stores a user's primary
API key or Firebase refresh token.

## Environment variables

`internal/config.Load()` reads all configuration from the environment and
fails fast, naming every missing/invalid setting, if anything required is
absent. In `production` (`ENV=production`), every URL-valued setting must use
`https`.

### Required (no default)

| Variable | Purpose |
| --- | --- |
| `MCP_BASE_URL` | This service's own public base URL, e.g. `https://mcp.httpsms.com`. Used as the JWT issuer and to derive `MCP_AUDIENCE`. |
| `HTTPSMS_API_URL` | The httpSMS API base URL, e.g. `https://api.httpsms.com`. Used to derive `API_AUDIENCE`. |
| `REDIS_URL` | Connection string for OAuth, rate limits, and confirmations. For Redis Cluster, use a seed node and set `REDIS_CLUSTER=true` (see [Redis](#redis)). |
| `FIREBASE_PROJECT_ID` | Firebase project used to verify ID tokens during login. |
| `HTTPSMS_WEB_URL` | Trusted web app origin, e.g. `https://httpsms.com`. Required in production; defaults to `http://localhost:3000` locally. |
| `AXIOM_TOKEN` | Required on Cloud Run or with `ENV=production`. Set it directly on the Cloud Run service. |
| `AXIOM_DATASET_EVENTS` | Required on Cloud Run or with `ENV=production`. The deploy job reads the GitHub Actions repository variable of the same name. |
| `MCP_SIGNING_KEY_ID` | The `kid` this instance signs with and publishes at `/.well-known/jwks.json`. |
| `MCP_SIGNING_PRIVATE_KEY` **or** `MCP_SIGNING_PRIVATE_KEY_FILE` | PEM-encoded RSA private key (>=2048 bits, PKCS#1) used to sign MCP access tokens and API delegation tokens. Exactly one of these two must be set. |

### Optional (safe defaults)

| Variable | Default | Purpose |
| --- | --- | --- |
| `ENV` | `local` | Set to `production` in Cloud Run to enforce HTTPS on every configured URL. |
| `REDIS_CLUSTER` | `false` | Enable Redis Cluster routing for all OAuth state, registration and tool rate limits. |
| `PORT` | `8080` | TCP port the HTTP server listens on. Cloud Run supplies this automatically; do not set it manually in Cloud Run. |
| `FIREBASE_CERTS_URL` | Google's public Firebase X.509 certificate endpoint (`https://www.googleapis.com/robot/v1/metadata/x509/securetoken@system.gserviceaccount.com`) | Override only for local/test identity providers. The endpoint must serve a flat JSON object mapping key ID to a PEM-encoded X.509 certificate; a JWKS (`{"keys": [...]}`) document is **not** supported. |
| `MCP_AUDIENCE` | `<MCP_BASE_URL>/mcp` | Audience MCP access tokens are bound to. |
| `API_AUDIENCE` | `<HTTPSMS_API_URL>` | Audience API delegation tokens are bound to. **Must match** the API's `MCP_AUTH_AUDIENCE` (see [Coordinating with the API](#coordinating-with-the-api)). |
| `MCP_ACCESS_TOKEN_TTL` | `15m` | MCP access token lifetime. |
| `API_DELEGATION_TOKEN_TTL` | `2m` | Downstream API delegation token lifetime. |
| `AUTHORIZATION_CODE_TTL` | `2m` | OAuth authorization code lifetime. |
| `REFRESH_TOKEN_TTL` | `720h` (30 days) | OAuth refresh token lifetime. Refresh grants are limited to 60 rotations per verified user per hour across clients. On `429`, keep the current token and wait for `Retry-After`. |
| `CONFIRMATION_TTL` | `5m` | Primary API-key-rotation confirmation handle lifetime. |
| `HTTP_TIMEOUT` | `10s` | Bounds every outbound call to the httpSMS API and to OAuth client metadata documents. |
| `READ_TOOLS_PER_MINUTE` | `120` | Per-user rate limit for read-only tools. |
| `SEND_TOOLS_PER_MINUTE` | `30` | Per-user rate limit for `send_sms`. |
| `KEY_CREATES_PER_HOUR` | `10` | Per-user rate limit for `create_phone_api_key`. |
| `KEY_ROTATIONS_PER_HOUR` | `3` | Per-user rate limit for `rotate_user_api_key`. |
| `AXIOM_DATASET_METRICS` | unset | Axiom OpenTelemetry metrics dataset. GitHub Actions defaults this to `metrics` on Cloud Run. The Axiom token must have ingest permission for this dataset. |
| `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | unset | OTLP/HTTP metrics endpoint (including `/v1/metrics`). This or `OTEL_EXPORTER_OTLP_ENDPOINT` overrides Axiom for metrics. |
| `AXIOM_OTLP_ENDPOINT` | `us-east-1.aws.edge.axiom.co` | Override the Axiom OTLP/HTTP endpoint, for example for another Axiom region. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` / `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | unset | Standard OpenTelemetry trace-export destination. When either is set it takes precedence over the Axiom trace exporter; all standard OTLP/HTTP headers and TLS variables remain supported. |

None of the values above have a safe committed default for secrets: `.env`
files, `*.pem`/`*.key` files, and anything matching `mcp/.dockerignore` must
never be committed. See [Secrets and redaction](#secrets-and-redaction).

## Local startup

```bash
cd mcp
go run ./cmd/server
```

For local runs from `mcp` or `mcp/cmd/server`, the server reads `mcp/.env`
without overriding exported variables. Cloud Run skips this file.
For browser authorization, start `pnpm dev` in `web` in a second terminal.
Use `PORT=8082` and `MCP_BASE_URL=http://localhost:8082` in `mcp/.env`
to match the web app's default. Connect your client to `http://localhost:8082/mcp`.
Sign in on `http://localhost:3000` in the same browser to skip the login step.

A quick way to generate a local throwaway signing key:

```bash
install -d -m 700 "$HOME/.config/httpsms-mcp"
export MCP_SIGNING_PRIVATE_KEY_FILE="$HOME/.config/httpsms-mcp/local-key.pem"
(umask 077; openssl genrsa -out "$MCP_SIGNING_PRIVATE_KEY_FILE" 2048)
export MCP_SIGNING_KEY_ID=local-dev-1
```

A local standalone Redis (`redis-server`, or the one already provided by
`tests/docker-compose.yml`) satisfies `REDIS_URL`.

## Tests and CI

```bash
cd mcp
go test -race ./...
go build ./cmd/server
```

Set `CHROME_BIN` to a local Chromium executable to also exercise the OAuth
consent callback across the web, MCP, and client origins with browser CSP enforcement.

The unit suite is hermetic: Redis is faked with `miniredis`, and every HTTP
dependency (the httpSMS API, Firebase certificates, Client ID Metadata
Documents) is served by an in-process `httptest` server. No Docker stack and no
network access are required.

The `integration-tests` job of [CI/CD](../.github/workflows/ci.yaml)
builds the MCP image before starting the [full-stack suite](../tests/README.md).
The Go race tests run alongside the integration tests. Both must pass before
CI publishes an image.

## Health and MCP URLs

| Path | Purpose |
| --- | --- |
| `GET /healthz`, `GET /health` | Unauthenticated process health. It does not probe Redis or the API. |
| `POST /mcp` | The MCP Streamable HTTP endpoint. Requires a valid MCP access token. |
| `GET /.well-known/oauth-protected-resource`, `GET /.well-known/oauth-protected-resource/mcp` | OAuth protected-resource metadata. |
| `GET /.well-known/oauth-authorization-server` | OAuth authorization-server metadata. |
| `GET /.well-known/jwks.json` | This service's public signing key(s), consumed by MCP clients and by the httpSMS API's delegated-auth middleware. |
| `POST /oauth/register` | Legacy Dynamic Client Registration (compatibility only; Client ID Metadata Documents are preferred). |
| `GET /oauth/authorize`, `POST /oauth/consent`, `POST /oauth/firebase/complete`, `POST /oauth/token` | OAuth authorization-code + PKCE flow. |

Authorization starts are limited across instances to 120 per minute per
validated client, with a 16 KiB query limit. Uncached metadata lookups have a
separate Redis budget of ten per five seconds per source IPv4 address or
IPv6 /64, checked before DNS. Cached and registered clients bypass this
network budget. Direct listeners use the TCP peer. On Cloud Run (`K_SERVICE`
set), the rightmost `X-Forwarded-For` entry must be supplied by the ingress.
An additional upstream proxy can cause its clients to share that proxy's budget.
A full budget returns `429` with `Retry-After`; Redis
unavailability returns `503` without creating a transaction. The web app
receives a ten-minute transaction reference in the URL fragment, looks up
the validated request, and posts the selected scopes and Firebase ID token
to MCP only on approval. Denial needs no token. Both POSTs require the
configured web origin. The browser navigates separately to the registered
callback with the authorization code or error.

Cloud Run supplies the listen port through `PORT`; the container's `EXPOSE
8080` documents the default used both locally and by the GitHub Actions
`--port=8080` deploy flag. These must stay in sync: if `PORT` is ever
overridden in Cloud Run, `--port` in `ci.yaml` must change to match,
or the health check will fail and the revision will never become ready.

## Observability

Like the API, MCP uses zerolog's console writer on stderr locally and sends
structured events directly to Axiom in production or on Cloud Run. Startup
requires `AXIOM_TOKEN` and `AXIOM_DATASET_EVENTS`. The server flushes logs on shutdown.

The server emits nested OpenTelemetry spans for:

- every inbound HTTP request;
- every inbound MCP method, including tool calls and prompt requests;
- every outbound MCP method sent from the server to the client, including
  sampling and elicitation requests;
- every outbound call to the httpSMS API.

MCP spans include only the protocol method, direction, outcome, and the
tool/prompt name where applicable. Tool arguments, prompt text, sampled
messages, resource URIs, response bodies, OAuth values, API keys, and bearer
tokens are never attached to spans or logs. Structured HTTP and MCP logs carry
the matching `trace_id` and `span_id`, allowing an Axiom query to move between
an event and its trace.

The `mcp.tool.calls` OpenTelemetry delta counter counts each authenticated
inbound `tools/call` attempt once, including failed calls and confirmation
retries. Discovery, tool listing, OAuth requests and outbound MCP messages
are excluded. Metrics are exported every 30 seconds and flushed on shutdown.
Cloud Run CPU throttling can delay exports while an instance is idle.

`mcp.client.name` is a bounded family such as `Claude` or `Copilot`, not
the raw client name. `mcp.client.source` records whether the name came from
MCP `clientInfo.name` (`client_info`), OAuth registration (`oauth`, including
the known Copilot CLI metadata URL for old grants), or neither (`unknown`,
reported as `Other`). The OAuth hint survives refresh without a lookup per
call. Client names are self-reported, never used for authorization. No user
agent, user ID, client ID, version, or tool argument is a metric label.
`mcp.outcome` separates `success` from `error`.

For calls per client per five minutes in Axiom, sum the exported deltas:

```mpl
metrics:`mcp.tool.calls` | align to 5m using sum | group by `mcp.client.name` using sum
```

The official `modelcontextprotocol/go-sdk` does not currently provide a
built-in OpenTelemetry integration. It exposes `AddReceivingMiddleware` and
`AddSendingMiddleware` as its tracing/metrics integration points; this server
instruments both directions through those APIs.

## GitHub Actions deployment

The runner compiles the binary and supplies it to `mcp/Dockerfile` as the
`builder` context. Compose runs `http-sms-mcp:test`. After tests pass on
`main`, [CI/CD](../.github/workflows/ci.yaml) transfers that same image to
`Deploy MCP` as an artifact. The job pushes it to
`us.gcr.io/httpsms-86c51/http-sms-mcp` and normally deploys the pushed digest
to the Cloud Run service `httpsms-mcp` in `us-east1`. There is no Cloud Build
trigger or second build.
On pushes to `main`, MCP deployment also waits for API deployment.
To deploy MCP alone, choose **Actions → CI/CD → Run workflow → main**;
the integration suite still runs and must pass.

### First deployment

1. In `httpsms-86c51`, create `http-sms-mcp-runtime` and grant the existing
   GitHub deployer Service Account User on that identity and Artifact Registry
   Writer on `us.gcr.io`. Reuse the API's `GCP_WORKLOAD_IDENTITY_PROVIDER`
   and `GCP_SERVICE_ACCOUNT` GitHub secrets.
2. Under **Settings → Secrets and variables → Actions → Variables**, set
   `AXIOM_DATASET_EVENTS` to the API's events dataset name and
   `MCP_PUBLISH_ONLY=true` before merging. The `main` workflow still tests
   and publishes MCP, but skips its Cloud Run deployment. API and web
   deployments are unaffected.
3. After merge, copy the full `@sha256:` image reference from the successful
   CI/CD run summary. In **Cloud Run → httpsms-mcp → Edit & deploy new revision**,
   replace the private placeholder image with this tested digest. If the service
   does not exist, create it in `us-east1` on port `8080` using runtime identity
   `http-sms-mcp-runtime@httpsms-86c51.iam.gserviceaccount.com`.
   Add the direct environment variables below in **Containers → Variables & Secrets**
   in the same revision as the tested image. Never give the placeholder credentials.

| Set directly on Cloud Run and preserved on redeploy | Value |
| --- | --- |
| `MCP_SIGNING_PRIVATE_KEY` | Fresh production RSA private key, at least 2048 bits, with real PEM line breaks |
| `MCP_SIGNING_KEY_ID` | Unique key ID, e.g. `prod-mcp-key-1` |
| `REDIS_URL` | Production Redis Cluster seed URL, database 0 |
| `AXIOM_TOKEN` | Axiom ingest token for both the events and metrics datasets |

Also set these non-secret values for the first revision. Subsequent deployments
refresh only these values with `--update-env-vars`:

```dotenv
ENV=production
MCP_BASE_URL=https://mcp.httpsms.com
HTTPSMS_API_URL=https://api.httpsms.com
HTTPSMS_WEB_URL=https://httpsms.com
FIREBASE_PROJECT_ID=httpsms-86c51
REDIS_CLUSTER=true
AXIOM_DATASET_EVENTS=<same dataset name as the GitHub variable>
AXIOM_DATASET_METRICS=metrics
```

### Enable traffic and automatic updates

1. Once the tested MCP revision is ready and serving all traffic, allow public
   invocation for OAuth discovery and sign-in. The `/mcp` route
   still requires a bearer token. Grant the GitHub deployer Cloud Run Developer
   on `httpsms-mcp`, then configure the domain below. Verify `/healthz`, OAuth
   discovery, and a signed-in `list_phones` call.
2. Delete `MCP_PUBLISH_ONLY` from the repository variables to enable normal
   updates. If `main` advanced during setup, run CI/CD on `main` again.

## One-time custom-domain mapping

Ensure the Cloud project has verified ownership of `httpsms.com` in Google
Search Console before creating its first domain mapping. Existing
`app.httpsms.com` or `api.httpsms.com` mappings usually mean this prerequisite
is already satisfied.

`mcp.httpsms.com` is mapped once, not on every deploy:

```bash
gcloud beta run domain-mappings create \
  --service=httpsms-mcp \
  --domain=mcp.httpsms.com \
  --region=us-east1
```

Then add the DNS records the command prints (typically a `CNAME` to
`ghs.googlehosted.com` or the A/AAAA records Cloud Run reports) at the DNS
provider for `httpsms.com`. Verify with:

```bash
gcloud beta run domain-mappings describe \
  --domain=mcp.httpsms.com --region=us-east1 \
  --format="value(status.conditions)"
dig +short mcp.httpsms.com
curl -sf https://mcp.httpsms.com/healthz
```

`MCP_BASE_URL` must already be `https://mcp.httpsms.com` (see
the `Deploy MCP to Cloud Run` step) **before** mapping the domain: this service
signs every JWT with that value as the issuer, and OAuth/MCP discovery
documents publish it as the resource/issuer URL. Changing `MCP_BASE_URL`
after clients have discovered the old value invalidates every previously
issued MCP access and refresh token (see rotation notes below) and
re-triggers client-side discovery.

## Web consent and Firebase

The web app is the only consent UI. Deploy `web/` with its `MCP_BASE_URL`
set to the MCP origin. Serve `/oauth/consent` from its generated HTML file,
not the generic SPA fallback, and preserve the no-framing and no-referrer
headers. Set `HTTPSMS_WEB_URL` on MCP to the exact origin where users sign
in. Only the web app domain needs Firebase authorization. The web app and
MCP must use the same `FIREBASE_PROJECT_ID`; the Firebase browser API key
and auth domain belong only in `web/`.

## Coordinating with the API

This service and `api/` share exactly one trust relationship: the API trusts
this service's JWKS to validate delegated API JWTs (see design doc,
"Delegated MCP-to-API Authentication"). The API side needs three variables
set (in `api`'s own deployment, not here):

| API variable | Must equal |
| --- | --- |
| `MCP_AUTH_ISSUER` | This service's `MCP_BASE_URL` (with no trailing slash). |
| `MCP_AUTH_AUDIENCE` | This service's `API_AUDIENCE` (defaults to `HTTPSMS_API_URL`). |
| `MCP_AUTH_JWKS_URL` | `https://mcp.httpsms.com/.well-known/jwks.json`. |

The API's JWKS cache (`api/pkg/auth/mcp_jwks.go`) refreshes on demand for
an unknown `kid` or after a 15-minute TTL. Fetches are limited to one per
minute per instance, so an initial request after rotation may fail even
when the correct key is published. No API restart is required.

The API verifies the delegated token and required scope on every request.
Successful user ID and email lookups share the API and phone key Ristretto
cache, under a separate key prefix with a fixed two-minute TTL. Account
deletion invalidates the local entry immediately; other API instances can
retain it until expiry. Tokens and permissions are not cached here.

## Signing-key rotation

This service holds exactly **one** active signing key/`kid` at a time (see
`internal/auth.KeySet`); it does not publish overlapping old+new keys in its
JWKS. Rotation therefore works like this, in order:

1. Generate a new RSA private key (>=2048 bits) and choose a **new, never
   reused** `kid` (e.g. append an incrementing suffix: `prod-mcp-key-2`).
2. Update `MCP_SIGNING_PRIVATE_KEY` and `MCP_SIGNING_KEY_ID` together on
   `httpsms-mcp` in one Cloud Run revision. Avoid splitting traffic between
   revisions using different signing keys.
3. Confirm `/.well-known/jwks.json` now serves the new `kid` and that the API
   picks it up (its cache self-heals; see above). Watch API logs for
   delegated-auth failures during the rollout window.
4. **Expected, safe side effect:** every previously issued MCP access token
   (`MCP_ACCESS_TOKEN_TTL`, default 15 minutes) can no longer be verified
   once the old key is gone from this service's in-memory `KeySet`, because
   verification here has no fallback to an old key. Connected MCP clients see
   a `401` and must use their (unaffected) refresh token to obtain a new
   access token signed with the new key — refresh tokens are opaque, hashed,
   Redis-stored values unrelated to the signing key, so they are **not**
   invalidated by rotation.

Rotate on a schedule and immediately, out of band, if the private key or its
`.pem`/`.env` file is ever suspected compromised.

## Redis

Use Redis **6.2 or newer** with `GETDEL` and Lua scripting enabled.
GitHub Actions deploys with `REDIS_CLUSTER=true`. Standalone Redis remains
the default for local and self-hosted runs unless you set `REDIS_CLUSTER=true`.
For Redis Cluster, use database 0 and
make sure the advertised primary nodes are reachable. Use `rediss://` for TLS.
Cluster mode places refresh records, family pointers and replay markers
in one hash slot so rotation and revocation remain atomic. Other records
are sharded normally. Switching modes requires a fresh sign-in.

To exercise real slot enforcement, set `MCP_TEST_REDIS_CLUSTER_URL` to a
**disposable test cluster** and run `go test -count=1 ./internal/oauth -run TestClusterOAuthOperations`
from `mcp`. Do not point the test at production.

For a private Memorystore
address, configure Cloud Run Direct VPC egress or a Serverless VPC Access
connector and firewall access to Redis. Check connectivity independently of
`/healthz` before sending traffic.

## Removing `2025-11-25` compatibility

This service currently negotiates both MCP `2026-07-28` (primary) and
`2025-11-25` (temporary compatibility, per the design doc's rollout step 7).
When client telemetry confirms `2025-11-25` initialization requests have
stopped:

1. Remove the legacy negotiation path and its tests in
   `internal/server` (search for `2025-11-25`).
2. Update the protected-resource/authorization-server metadata and any
   client-facing documentation that still mentions the legacy version.
3. Deploy and confirm `TestLegacyInitializeNegotiates20251125`-equivalent
   coverage has been removed, not just skipped.

This is a follow-up code change, not a configuration flag — there is no
environment variable that disables `2025-11-25` today.

## Deployment and rollback

Deploy:

```bash
gh workflow run ci.yaml --ref main
```

Each deploy publishes both `:<github-run-id>` and `:latest` image tags. To roll
back to a previously known-good commit's image without rebuilding:

```bash
gcloud run deploy httpsms-mcp \
  --image=us.gcr.io/$PROJECT_ID/http-sms-mcp:<previous-run-id> \
  --region=us-east1 --platform=managed --port=8080
```

Cloud Run also keeps prior revisions: you can shift traffic back instantly
without a new image, without touching secrets, via:

```bash
gcloud run services update-traffic httpsms-mcp \
  --region=us-east1 --to-revisions=<previous-revision-name>=100
```

`update-traffic` restores the prior revision's environment, including its
signing key. Redeploy an older image instead if you need to retain the
current credentials.

## Secrets and redaction

- Never commit `.env` files, `*.pem`/`*.key` files, or literal secret values
  into `ci.yaml`, `Dockerfile`, or any other tracked file (enforced
  by `mcp/.dockerignore` for image layers; enforce it for source control with
  your usual pre-commit/secret-scanning tooling).
- Configure runtime credentials directly in Cloud Run, not GitHub Actions.
  Restrict access to revision configuration because it contains those values.
- The following must never appear in logs, traces, metrics, or error
  messages: MCP and downstream bearer tokens, Firebase ID tokens,
  authorization codes and refresh tokens, PKCE verifiers, primary and phone
  API keys, and SMS content/attachment payloads. Tool results that return a
  newly created or rotated key include it in both text and structured
  content in the same response. Treat both as sensitive. This service
  never caches the key.
