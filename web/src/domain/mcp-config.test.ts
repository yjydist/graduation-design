import { describe, expect, it } from "vitest";
import { mcpConfig } from "./mcp-config";

describe("MCP client configuration", () => {
  it("includes the current domain endpoint and one-time bearer", () => {
    expect(JSON.parse(mcpConfig("https://a.local:8443", "/mcp", "mcp_sample"))).toEqual({
      mcpServers: {
        procurement: {
          type: "http",
          url: "https://a.local:8443/mcp",
          headers: { Authorization: "Bearer mcp_sample" },
        },
      },
    });
  });

  it("rejects endpoints that could send the bearer to another origin", () => {
    for (const invalid of ["//other.local/mcp", "/api/mcp", "/mcp?redirect=1", "/mcp#test"]) {
      expect(() => mcpConfig("https://a.local:8443", invalid, "mcp_sample")).toThrow();
    }
  });
});
