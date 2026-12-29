# Sign-in test server

A temporary server that proves that a real MCP client, such as Claude, can sign in. It has one tool, `whoami`. Do not put real data in it.

It must be reachable from the internet over HTTPS, and it must be able to reach the internet, because it fetches the client's document.

## Deploy

Build the normal `Dockerfile` with one build argument:

| Setting | Value |
|---|---|
| Build argument | `PACKAGE=./cmd/signintest` |
| Environment variable | `PUBLIC_URL=https://your-address.example.com` (no slash at the end) |
| Port | `8080` |
| Volume | `/pb/pb_data` |

Create a superuser inside the container:

```bash
/pb/pocketbase superuser upsert you@example.com 'a-long-password' --dir=/pb/pb_data
```

Then open `/_/` and add a record with a password to `users`.

## Test

1. In Claude, add a custom connector with the URL `https://your-address.example.com/mcp`.
2. Sign in with the `users` account, and ask Claude to call `whoami`. It should show that account and the profile `users`.
3. Do the same with `/mcp/admin` and the superuser.
4. Change the password of the `users` account. The next call must ask you to sign in again.

To try your own design, add an `mcp_ui` directory at `/pb/mcp_ui`. See `examples/project/mcp_ui`.

The consent page supports only passwords so far, without MFA. Refused requests are listed under Logs in the dashboard.
