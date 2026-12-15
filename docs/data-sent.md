# What cld sends

This page lists what `cld` sends beyond the API request you asked for: the headers every
request carries, the agent attribution it adds, what `cld init` sends to create a claimable
cloud, what `cld login` sends, and the one request bare `cld` makes on its own. It is written
from the code. Everything not listed here is not sent.

In short: no telemetry, no update check, no crash reports. Each request goes to a Cloudinary
host for the command you ran. `DO_NOT_TRACK` set to any value turns agent attribution off.

## Where requests go

| Host | Used for |
| --- | --- |
| `https://api.cloudinary.com` | The Admin, Upload and Search APIs, notifications, and creating a claimable cloud. `upload_prefix` in the address (or `CLOUDINARY_UPLOAD_PREFIX`) replaces it |
| The delivery host in an asset's URL, such as `res.cloudinary.com` | `cld download` and `cld sync --pull` fetch stored originals from it; `cld migrate` sends one `HEAD` request for each file's delivery URL, so that the service fetches the file through the upload mapping (none with `--dry-run`) |
| `https://oauth.cloudinary.com` | `cld login`, refreshing a sign-in, and `cld logout` |
| `https://api-gateway-production.cloudinary.app` | `cld login` lists the environments of the account you signed in to |

`cld url`, `cld utils`, `cld learn`, `cld errors`, `cld completion`, help and `--version` send
nothing. `--dry-run` on a write shows the request it would send, headers included, and sends
nothing.

## The User-Agent header

Every request sends:

```text
User-Agent: CloudinaryCLI/<version> (Go; <os>/<arch>)
```

such as `CloudinaryCLI/2.0.0-beta.1 (Go; darwin/arm64)`: the version of `cld`, and the
operating system and processor it was built for. It goes to every host above, including the
sign-in server and delivery hosts. It cannot be turned off.

## Agent attribution

API requests can carry one more header, saying which agent tool runs `cld` and, when you say so,
which model and where the agent learned of `cld`:

```text
X-Cld-Agent-Referral: surface="claude-code", model="opus", source="docs"
```

It has three members, each sent only when known:

- `surface`, the agent tool. It is detected from environment variables the tool sets, first
  match wins:

  | Variable | Surface |
  | --- | --- |
  | `CLAUDECODE` equal to `1` | `claude-code` |
  | `CLAUDE_CODE_ENTRYPOINT`, any value | `claude-code` |
  | `CURSOR_TRACE_ID`, any value | `cursor` |
  | `CURSOR_AGENT`, any value | `cursor` |
  | `GEMINI_CLI`, any value | `gemini-cli` |
  | `CODEX_SANDBOX`, any value | `codex` |

  Only the surface name is sent, never the variable's value.
- `model` and `source`, only when given: with `--referral 'model=..., source=...'`, or else in
  `CLD_AGENT_REFERRAL` in the same form. A `surface` given there replaces the detected one.
  Other members are dropped, as are values that are not printable ASCII or contain `"` or `\`.
  A value that yields nothing is ignored with a warning.

The header is at most 128 characters: past that, `source` and then `model` are left out. With
nothing known, no header is sent.

**Which requests carry it**: every request to the Cloudinary API made through `cld`'s API
client: the Admin, Upload and Search APIs, `cld api`, the old CLI's commands, notifications,
the welcome screen's usage request, the credential checks of `cld whoami`, `cld config -n` and
`cld init`, and the request that creates a claimable cloud. It is not sent to delivery hosts
(`cld download`, `cld sync --pull`, `cld migrate`), to the sign-in server, or to the environment listing
gateway.

**How to turn it off**: set `DO_NOT_TRACK` to any non-empty value. The header is then never
sent, whatever `--referral` or `CLD_AGENT_REFERRAL` say, and `cld init` leaves the agent fields
below out of its request. There is no flag or `cld config` setting for this, and no way to stop
the surface being detected other than `DO_NOT_TRACK`.

## cld init: creating a claimable cloud

When no credentials are set up, `cld init` creates a claimable cloud with one request, sent once
and never retried:

```text
POST https://api.cloudinary.com/v1_1/provisioning/clouds
```

with no credentials, the User-Agent and attribution headers above, and a JSON body of these
fields, each left out when it has no value:

| Field | Value | From |
| --- | --- | --- |
| `delivery_ips` | Extra addresses the cloud may deliver media to until it is claimed | `--ip`, up to 3 |
| `email` | An email address to fill in on the claim page | `--email` |
| `agent_framework` | The agent tool, as in `surface` above | Detected, or `--referral` / `CLD_AGENT_REFERRAL` |
| `agent_llm_model` | The model, as in `model` above | `--referral` / `CLD_AGENT_REFERRAL` only |
| `agent_goal` | What you are trying to do, in your words | `--goal` |

Nothing else about you or the machine is in the body. As with any request, the service sees the
address the request comes from; the cloud delivers media only to the addresses it was created
from (and those given with `--ip`) until someone claims it. With `DO_NOT_TRACK` set,
`agent_framework` and `agent_llm_model` are not sent; `email`, `agent_goal` and `delivery_ips`
are sent only when you pass their flags. `cld init --dry-run` sends nothing.

When credentials are already set up, `cld init` sends one request to check them (`--no-check`
skips it) and creates nothing.

## cld login and cld logout

`cld login` opens the browser at `https://oauth.cloudinary.com/oauth2/auth` with: the response
type `code`, `cld`'s public client ID (or `CLOUDINARY_OAUTH_CLIENT_ID`), the redirect address
`http://127.0.0.1:49421/callback` (`CLOUDINARY_OAUTH_REDIRECT_PORT` changes the port), the scopes
`openid offline_access asset_management upload`, a random `state`, and a PKCE challenge. The
browser comes back to that address on your own machine, which only listens on `127.0.0.1`.

`cld` then sends, to `https://oauth.cloudinary.com`:

- `POST /oauth2/token` with the code, the PKCE verifier, the redirect address and the client ID,
  to get tokens; and later, to refresh a sign-in, with the refresh token and the client ID.
- `POST /oauth2/revoke` with the refresh token and the client ID, when you run `cld logout`.

To choose clouds, `cld login` without `--cloud` lists the account's environments with
`GET https://api-gateway-production.cloudinary.app/v2605/platform/customers`, sending the access
token, the page number and a sort order, and an `X-Cld-Cloud-Name` header naming a cloud only
when the gateway asks for one. Each cloud you choose is then checked with one API request. The
tokens are used only with these hosts and the Cloudinary API.

These requests carry the User-Agent and no attribution header.

## Bare cld: the welcome screen's usage request

Running `cld` with no arguments in a terminal shows a welcome screen. When credentials are set
up, it reads the cloud's plan and usage with one request, `GET /v1_1/<cloud>/usage` to the
Admin API, within 1.2 seconds, and keeps the answer for an hour under the user cache directory
([docs/platforms.md](platforms.md#where-the-cache-lives) says where it is on each system)
(`cld/welcome/usage.json`: cloud name, plan, the numbers shown, when they were fetched). It
carries the User-Agent and, if any, the attribution header. Set `CLD_NO_USAGE` to any value to
skip it. Off a terminal, in CI, or with any argument, `cld` shows help and sends nothing.

## Update checks

None. `cld` never checks for a newer version.

## Telemetry

None. `cld` sends no usage statistics, crash reports or analytics anywhere. Nothing is sent
unless a command needs a request to do what you asked, as listed above.
