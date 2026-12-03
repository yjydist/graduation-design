/** Builds the connection fragment for the current domain's MCP endpoint. */
export function mcpConfig(origin: string, endpoint: string, bearer: string): string {
  const base = new URL(origin);
  const target = new URL(endpoint, base);
  if (target.origin !== base.origin || target.pathname !== "/mcp" || target.search || target.hash || target.username || target.password) {
    throw new Error("Unexpected MCP endpoint");
  }
  return JSON.stringify({
    mcpServers: {
      procurement: {
        type: "http",
        url: target.href,
        headers: { Authorization: `Bearer ${bearer}` },
      },
    },
  }, null, 2);
}
