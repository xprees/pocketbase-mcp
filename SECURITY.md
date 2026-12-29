# Security policy

## Report a problem

Please report it privately, with [Report a vulnerability](https://github.com/xprees/pocketbase-mcp/security/advisories/new) on GitHub. Do not open a public issue. Say which version you use and how to reproduce the problem.

For problems in PocketBase itself, contact its author.

## Supported versions

Only the newest image gets fixes. Every image is scanned before it is published, and the newest one again every night. A published version never changes, so a fix is always a new version.

## Check where an image comes from

```bash
gh attestation verify oci://ghcr.io/xprees/pocketbase-mcp:VERSION --repo xprees/pocketbase-mcp
```

## What the server promises

- An MCP client reaches only what `mcp.yaml` lists for its profile, with the rights of the account that connected it.
- System collections, passwords and tokens never leave the server through MCP.
- An app or key stops working at once when it is revoked, when the account's password changes, or when the account may no longer sign in.

It cannot protect against these:

- **Text in records that gives orders to the AI.** Anyone who can write a record that someone else's AI reads can try this. Keep whitelists small, leave out `delete`, and mark destructive tools.
- **Your own tools.** Code in hooks skips API rules unless it checks them.
- **A person who approves an app they should not trust.** The consent page shows where the app comes from and where it sends people.
