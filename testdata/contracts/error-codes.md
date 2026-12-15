<!-- The error-code and HTTP status tables of the cld contract, copied from its spec.
internal/core/clierr's TestErrorTablesFixture checks this copy wherever the spec exists. -->

### Error codes

| Code | Exit code | Meaning | Generic fix |
| --- | --- | --- | --- |
| (success) | 0 | The run worked | |
| `INTERNAL` | 1 | A bug in the CLI | Report it at https://github.com/cloudinary/cloudinary-cli/issues with the command that was run |
| `USAGE` | 2 | Bad or missing arguments, unknown command, input needed but prompting is off | Shown per case; names the flag or the closest command |
| `AUTH_MISSING` | 3 | No credentials found | Sign in or set credentials |
| `AUTH_INVALID` | 3 | Credentials rejected | Sign in again or check the credentials |
| `FORBIDDEN` | 3 | Credentials valid but not allowed to do this | Use credentials with access, or ask an admin |
| `NOT_FOUND` | 4 | The named thing does not exist | Check the name; list what exists |
| `CONFLICT` | 5 | The thing already exists or is in the wrong state | Shown per case |
| `API` | 6 | The API rejected the request or failed | Read the server message; retry on a server failure |
| `NETWORK` | 7 | The API could not be reached | Check the connection and proxy settings |
| `RATE_LIMITED` | 8 | The rate limit was hit | Wait until the time given, then run the same command |
| `TIMEOUT` | 9 | The operation did not finish in time | Retry, or raise the timeout |
| `IO` | 10 | A local file could not be read or written | Check the path and permissions |
| `PARTIAL` | 11 | A batch finished with some items failed | Retry only the failed items listed |
| `CANCELLED` | 130 | Interrupted by the user | Run the command again |

HTTP status mapping for API errors:

| HTTP status | Code |
| --- | --- |
| 401 | `AUTH_INVALID` |
| 403 | `FORBIDDEN` |
| 404 | `NOT_FOUND` |
| 409 | `CONFLICT` |
| 420, 429 | `RATE_LIMITED` |
| 400 and any other 4xx | `API` |
| 5xx | `API` |
