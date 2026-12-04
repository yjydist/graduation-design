import { PageHeader } from "@/components/patterns/PageHeader";
import { McpCredentials } from "@/features/mcp/McpCredentials";

export function McpAccessPage() {
  return (
    <div className="space-y-6">
      <PageHeader title="MCP 接入与令牌" description="查看本域连接地址, 可用工具和令牌记录." />
      <McpCredentials />
    </div>
  );
}
