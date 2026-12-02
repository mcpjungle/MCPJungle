import { parse as parseToml } from "smol-toml";
import type { DashboardRegisterServerInput } from "./types";

type ConfigObject = Record<string, unknown>;

function isObject(value: unknown): value is ConfigObject {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function stringMap(value: unknown, field: string): Record<string, string> | undefined {
  if (value === undefined) return undefined;
  if (
    !isObject(value) ||
    Object.values(value).some((item) => typeof item !== "string")
  ) {
    throw new Error(`${field} values must all be strings.`);
  }
  return Object.fromEntries(Object.entries(value)) as Record<string, string>;
}

function isServerConfig(value: unknown): value is ConfigObject {
  return (
    isObject(value) &&
    (typeof value.command === "string" ||
      Array.isArray(value.command) ||
      typeof value.url === "string" ||
      typeof value.transport === "string" ||
      typeof value.type === "string")
  );
}

function entriesOf(config: ConfigObject): Array<[string, ConfigObject]> {
  for (const key of ["mcpServers", "mcp_servers", "mcp"] as const) {
    const servers = config[key];
    if (isObject(servers)) {
      return Object.entries(servers).filter(
        (entry): entry is [string, ConfigObject] => isObject(entry[1]),
      );
    }
  }
  if (isServerConfig(config)) {
    const name = typeof config.name === "string" ? config.name : "mcp-server";
    return [[name, config]];
  }
  return Object.entries(config).filter(
    (entry): entry is [string, ConfigObject] => isServerConfig(entry[1]),
  );
}

function toRegisterInput(
  name: string,
  config: ConfigObject,
): DashboardRegisterServerInput {
  const supportedKinds = [
    "stdio",
    "local",
    "http",
    "streamable-http",
    "streamable_http",
    "remote",
    "sse",
  ];
  for (const field of ["transport", "type"] as const) {
    const value = config[field];
    if (
      value !== undefined &&
      (typeof value !== "string" || !supportedKinds.includes(value.toLowerCase()))
    ) {
      throw new Error(`Server "${name}" has an unsupported ${field}.`);
    }
  }

  const kind = String(config.transport ?? config.type ?? "").toLowerCase();
  const isRemote =
    ["http", "streamable-http", "streamable_http", "remote", "sse"].includes(
      kind,
    ) ||
    (typeof config.url === "string" && !config.command);
  const description =
    typeof config.description === "string" ? config.description : "";
  const sessionMode =
    config.session_mode === "stateful" ? "stateful" : "stateless";
  const normalizedName =
    typeof config.name === "string" && config.name.trim()
      ? config.name.trim()
      : name.trim();
  if (!normalizedName) throw new Error("Server name is required.");

  if (isRemote) {
    if (typeof config.url !== "string" || !config.url.trim()) {
      throw new Error(`Server "${normalizedName}" is missing its URL.`);
    }
    const transport = kind === "sse" ? "sse" : "streamable_http";
    const headers = stringMap(config.headers ?? config.http_headers, "Header");
    if (
      transport === "sse" &&
      headers !== undefined &&
      Object.keys(headers).length > 0
    ) {
      throw new Error(
        'Server "' +
          normalizedName +
          '" has custom headers that cannot be imported for SSE transport.',
      );
    }
    if (
      config.bearer_token_env_var !== undefined ||
      config.env_http_headers !== undefined
    ) {
      throw new Error(
        'Server "' +
          normalizedName +
          '" references environment-backed HTTP credentials that cannot be resolved from the imported configuration.',
      );
    }
    const input: DashboardRegisterServerInput = {
      name: normalizedName,
      transport,
      session_mode: sessionMode,
      description,
      url: config.url.trim(),
    };
    const bearerToken =
      typeof config.bearer_token === "string" ? config.bearer_token : "";
    if (bearerToken) input.bearer_token = bearerToken;
    if (headers && Object.keys(headers).length > 0) input.headers = headers;
    return input;
  }

  const commandValue = config.command;
  const commandParts = Array.isArray(commandValue) ? commandValue : [];
  const command = Array.isArray(commandValue) ? commandParts[0] : commandValue;
  if (typeof command !== "string" || !command.trim()) {
    throw new Error(`Server "${normalizedName}" is missing its command.`);
  }
  const args = Array.isArray(commandValue) ? commandParts.slice(1) : config.args;
  if (
    args !== undefined &&
    (!Array.isArray(args) || args.some((arg) => typeof arg !== "string"))
  ) {
    throw new Error(`Server "${normalizedName}" args must be strings.`);
  }
  const env = stringMap(config.env ?? config.environment, "Environment variable");
  return {
    name: normalizedName,
    transport: "stdio",
    session_mode: sessionMode,
    description,
    command: command.trim(),
    args: (args ?? []) as string[],
    ...(env && Object.keys(env).length > 0 ? { env } : {}),
  };
}

/** Parse MCPJungle, mcpServers/mcp_servers, OpenCode, and Codex TOML configs. */
export function parseMcpConfig(text: string): DashboardRegisterServerInput[] {
  const source = text.trim();
  if (!source) throw new Error("Paste an MCP configuration first.");

  let config: unknown;
  try {
    config = JSON.parse(source);
  } catch {
    try {
      config = parseToml(source);
    } catch {
      throw new Error("Could not parse configuration. Check the JSON or TOML syntax.");
    }
  }
  if (!isObject(config)) throw new Error("The configuration must be a JSON or TOML object.");

  const entries = entriesOf(config);
  if (entries.length === 0) throw new Error("No MCP server configurations were found.");
  return entries.map(([name, server]) => toRegisterInput(name, server));
}
