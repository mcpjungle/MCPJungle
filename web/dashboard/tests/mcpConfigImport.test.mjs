import assert from "node:assert/strict";
import { parseMcpConfig } from "../src/lib/mcpConfigImport.ts";

const standard = parseMcpConfig(
  JSON.stringify({
    mcpServers: {
      filesystem: {
        command: "npx",
        args: ["-y", "server-filesystem"],
        env: { ROOT: "/tmp" },
      },
      remote: {
        type: "http",
        url: "https://example.com/mcp",
        headers: { Authorization: "Bearer secret" },
      },
    },
  }),
);
assert.equal(standard.length, 2);
assert.deepEqual(standard[0], {
  name: "filesystem",
  transport: "stdio",
  session_mode: "stateless",
  description: "",
  command: "npx",
  args: ["-y", "server-filesystem"],
  env: { ROOT: "/tmp" },
});
assert.equal(standard[1].transport, "streamable_http");
assert.deepEqual(standard[1].headers, { Authorization: "Bearer secret" });

const openCode = parseMcpConfig(
  JSON.stringify({
    mcp: {
      local: {
        type: "local",
        command: ["uvx", "package"],
        environment: { TOKEN: "value" },
      },
    },
  }),
);
assert.equal(openCode[0].command, "uvx");
assert.deepEqual(openCode[0].args, ["package"]);
assert.deepEqual(openCode[0].env, { TOKEN: "value" });

const codex = parseMcpConfig(
  [
    "[mcp_servers.clock]",
    'command = "uvx"',
    'args = ["clock-server"]',
    "[mcp_servers.clock.env]",
    'TZ = "UTC"',
  ].join("\n"),
);
assert.equal(codex[0].name, "clock");
assert.equal(codex[0].command, "uvx");
assert.deepEqual(codex[0].env, { TZ: "UTC" });

assert.throws(() => parseMcpConfig("not a config"), /Could not parse configuration/);
assert.throws(() => parseMcpConfig("{}"), /No MCP server configurations/);
for (const field of ["transport", "type"]) {
  assert.throws(
    () =>
      parseMcpConfig(
        JSON.stringify({
          name: "unsupported",
          [field]: "websocket",
          url: "https://example.com/mcp",
        }),
      ),
    /unsupported/,
  );
}

assert.throws(
  () =>
    parseMcpConfig(
      JSON.stringify({
        mcpServers: {
          sse: {
            type: "sse",
            url: "https://example.com/sse",
            headers: { "X-API-Key": "secret" },
          },
        },
      }),
    ),
  /cannot be imported for SSE transport/,
);

for (const field of ["bearer_token_env_var", "env_http_headers"]) {
  const value =
    field === "env_http_headers"
      ? '{ "X-API-Key" = "TOKEN_ENV" }'
      : '"TOKEN_ENV"';
  assert.throws(
    () =>
      parseMcpConfig(
        [
          "[mcp_servers.remote]",
          'url = "https://example.com/mcp"',
          field + " = " + value,
        ].join("\n"),
      ),
    /environment-backed HTTP credentials/,
  );
}
console.log("MCP config import parser tests passed.");
