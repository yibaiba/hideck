import { t } from '../i18n'
export type McpClientId = 'codex' | 'claude-code' | 'cursor' | 'gemini-cli' | 'hermes' | 'dsh' | 'pi' | 'grok-build'

type McpClient = {
  readonly id: McpClientId
  readonly name: string
  readonly configPath: string
  readonly format: 'TOML' | 'JSON' | 'YAML'
  readonly hint: string
  readonly verify: string
  readonly docsUrl: string
}

export const MCP_TOKEN_PLACEHOLDER = '<MCP_TOKEN>'
// Covers HiDeck's existing five-minute eSIM download operation.
const TOOL_TIMEOUT_SECONDS = 360
const MILLISECONDS_PER_SECOND = 1000

export const MCP_CLIENTS: readonly McpClient[] = [
  {
    id: 'codex', name: 'Codex', configPath: '~/.codex/config.toml', format: 'TOML',
    get hint() { return t('voiceOps.mcpClients.codex.hint') },
    get verify() { return t('voiceOps.mcpClients.codex.verify') },
    docsUrl: 'https://learn.chatgpt.com/docs/extend/mcp'
  },
  {
    id: 'claude-code', name: 'Claude Code', configPath: '~/.claude.json', format: 'JSON',
    get hint() { return t('voiceOps.mcpClients.claudeCode.hint') },
    get verify() { return t('voiceOps.mcpClients.claudeCode.verify') },
    docsUrl: 'https://code.claude.com/docs/en/mcp'
  },
  {
    id: 'cursor', name: 'Cursor', configPath: '~/.cursor/mcp.json', format: 'JSON',
    get hint() { return t('voiceOps.mcpClients.cursor.hint') },
    get verify() { return t('voiceOps.mcpClients.cursor.verify') },
    docsUrl: 'https://cursor.com/docs/context/mcp'
  },
  {
    id: 'gemini-cli', name: 'Gemini CLI', configPath: '~/.gemini/settings.json', format: 'JSON',
    get hint() { return t('voiceOps.mcpClients.geminiCli.hint') },
    get verify() { return t('voiceOps.mcpClients.geminiCli.verify') },
    docsUrl: 'https://geminicli.com/docs/tools/mcp-server/'
  },
  {
    id: 'hermes', name: 'Hermes Agent', configPath: '~/.hermes/config.yaml', format: 'YAML',
    get hint() { return t('voiceOps.mcpClients.hermes.hint') },
    get verify() { return t('voiceOps.mcpClients.hermes.verify') },
    docsUrl: 'https://hermes-agent.nousresearch.com/docs/user-guide/features/mcp'
  },
  {
    id: 'dsh', name: 'DeepSeek dsh', configPath: '$DSH_HOME/cordis.patch.yml', format: 'YAML',
    get hint() { return t('voiceOps.mcpClients.dsh.hint') },
    get verify() { return t('voiceOps.mcpClients.dsh.verify') },
    docsUrl: 'https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/mcp/mcp-client/README.md'
  },
  {
    id: 'pi', name: 'Pi Agent', configPath: '~/.pi/agent/mcp.json', format: 'JSON',
    get hint() { return t('voiceOps.mcpClients.pi.hint') },
    get verify() { return t('voiceOps.mcpClients.pi.verify') },
    docsUrl: 'https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/mcp.md'
  },
  {
    id: 'grok-build', name: 'Grok Build', configPath: '~/.grok/config.toml', format: 'TOML',
    get hint() { return t('voiceOps.mcpClients.grokBuild.hint') },
    get verify() { return t('voiceOps.mcpClients.grokBuild.verify') },
    docsUrl: 'https://docs.x.ai/build/features/mcp-servers'
  }
]

type ConnectionInput = { readonly endpoint: string; readonly token?: string }

export function getMcpClient(id: McpClientId): McpClient {
  const client = MCP_CLIENTS.find(client => client.id === id)
  if (!client) throw new Error(t('voiceOps.mcpClients.unknownClient', { id }))
  return client
}

export function buildMcpClientConfig(id: McpClientId, input: ConnectionInput): string {
  const authorization = `Bearer ${input.token || MCP_TOKEN_PLACEHOLDER}`
  const headers = { Authorization: authorization }
  if (id === 'codex' || id === 'grok-build') {
    const headerField = id === 'codex' ? 'http_headers' : 'headers'
    return [
      '[mcp_servers.hideck]', `url = ${JSON.stringify(input.endpoint)}`,
      `tool_timeout_sec = ${TOOL_TIMEOUT_SECONDS}`,
      `${headerField} = { Authorization = ${JSON.stringify(authorization)} }`
    ].join('\n')
  }
  if (id === 'hermes') {
    return [
      'mcp_servers:', '  hideck:', `    url: ${JSON.stringify(input.endpoint)}`,
      `    timeout: ${TOOL_TIMEOUT_SECONDS}`, '    headers:', `      Authorization: ${JSON.stringify(authorization)}`
    ].join('\n')
  }
  if (id === 'dsh') {
    return [
      '- insert:', '    - id: mcp-hideck', '      name: "@deepseek-ai/dsh-mcp-client"',
      '      config:', '        serverName: hideck', '        transport: streamable-http',
      `        url: ${JSON.stringify(input.endpoint)}`, `        toolCallTimeoutMs: ${TOOL_TIMEOUT_SECONDS * MILLISECONDS_PER_SECOND}`,
      '        headers:', `          Authorization: ${JSON.stringify(authorization)}`
    ].join('\n')
  }
  const server = jsonServerConfig(id, { url: input.endpoint, headers })
  return JSON.stringify({ mcpServers: { hideck: server } }, null, 2)
}

function jsonServerConfig(id: McpClientId, server: { url: string; headers: { Authorization: string } }) {
  switch (id) {
    case 'claude-code': return { type: 'http', ...server }
    case 'cursor': return server
    case 'gemini-cli': return { httpUrl: server.url, headers: server.headers, timeout: TOOL_TIMEOUT_SECONDS * MILLISECONDS_PER_SECOND }
    case 'pi': return { ...server, timeout: TOOL_TIMEOUT_SECONDS }
    default: throw new Error(t('voiceOps.mcpClients.notJson', { id }))
  }
}

export function buildMcpAgentInstructions(id: McpClientId, input: ConnectionInput): string {
  const client = getMcpClient(id)
  return [
    t('voiceOps.mcpClients.instructions.intro', { name: client.name }),
    t('voiceOps.mcpClients.instructions.endpoint', { endpoint: input.endpoint }),
    t('voiceOps.mcpClients.instructions.transport'),
    t('voiceOps.mcpClients.instructions.docs', { url: client.docsUrl }),
    t('voiceOps.mcpClients.instructions.configPath', { path: client.configPath }),
    client.hint,
    t('voiceOps.mcpClients.instructions.mergeScope'),
    ...(input.token ? [] : [t('voiceOps.mcpClients.instructions.placeholder')]),
    t('voiceOps.mcpClients.instructions.secrecy'),
    t('voiceOps.mcpClients.instructions.reachability'),
    '', `\`\`\`${client.format.toLowerCase()}`, buildMcpClientConfig(id, input), '```', '',
    client.verify,
    t('voiceOps.mcpClients.instructions.validate'),
    t('voiceOps.mcpClients.instructions.audio')
  ].join('\n')
}

// Keep the original generic JSON helper available to existing callers.
export function mcpClientConfig(endpoint: string, token?: string) {
  return buildMcpClientConfig('claude-code', { endpoint, token })
}
