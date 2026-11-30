import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { WORKBENCH_OPERATIONS } from "./contract.generated";
import { createAgentApi } from "./agent";
import { createBackendApi } from "./backend";
import { ApiClient } from "./client";

describe("OpenAPI browser contract", () => {
  it("generates the exact browser paths, DTOs, enum and error types from OpenAPI", () => {
    const generatorURL = new URL("../../scripts/generate-workbench-contract.mjs", import.meta.url);
    const generated = execFileSync(process.execPath, [
      "--input-type=module",
      "-e",
      `import { generateContract } from ${JSON.stringify(generatorURL.href)}; process.stdout.write(await generateContract());`,
    ], { encoding: "utf8" });
    const artifact = fileURLToPath(new URL("./contract.generated.ts", import.meta.url));
    expect(generated, "Run npm run api:generate in web/").toBe(readFileSync(artifact, "utf8"));
  });

  it("exposes every browser operation through the two clients", () => {
    const client = new ApiClient();
    const clientOperations = Object.keys({ ...createBackendApi(client), ...createAgentApi(client) });
    const publicOperations = Object.keys(WORKBENCH_OPERATIONS)
      .filter((operation) => operation !== "getOpenAPI")
      .map((operation) => operation === "chat" ? "sendChat" : operation);
    expect(clientOperations.sort()).toEqual(publicOperations.sort());
  });
});
