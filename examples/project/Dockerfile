# A project that uses the image. Replace xprees/pocketbase-mcp, and copy the digest from the GitHub release.
FROM ghcr.io/xprees/pocketbase-mcp:0.43.3-1
COPY mcp.yaml /pb/mcp.yaml
COPY pb_migrations /pb/pb_migrations
COPY pb_hooks /pb/pb_hooks
# Optional: your own look for the sign-in pages.
COPY mcp_ui /pb/mcp_ui
