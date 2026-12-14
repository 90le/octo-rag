import { OCTO_ID } from '../../config/octoBrand'

// Reserve octo for the messaging client by default. Keep existing profile names.
export const CLI_COMMANDS = ['octo-rag', OCTO_ID] as const
export type CLICommand = typeof CLI_COMMANDS[number]

/** The CLI appends /api/v1 itself; retain any reverse-proxy path prefix. */
export function buildCLIConnectCommand(apiBaseUrl: string, origin: string, command: CLICommand = CLI_COMMANDS[0]): string {
  let host = 'https://your-server.com'
  try {
    const url = new URL(apiBaseUrl, origin && origin !== 'null' ? origin : undefined)
    if (url.protocol === 'https:' || url.protocol === 'http:') {
      const path = url.pathname.replace(/\/+$/, '').replace(/\/api\/v1$/, '')
      host = `${url.origin}${path}`
    }
  } catch {
    // Desktop bindings can still be loading when the page first renders.
  }
  // POSIX shell quoting prevents URL characters from becoming shell syntax.
  const quotedHost = `'${host.replace(/'/g, `'"'"'`)}'`
  return `${command} profile add ${OCTO_ID} --host ${quotedHost} --use &&\n${command} auth login`
}

/** Render every copyable example using the same binary and profile. */
export function buildCLIQuickStart(apiBaseUrl: string, origin: string, command: CLICommand = CLI_COMMANDS[0]) {
  return {
    steps: [
      { key: 'install', command: `cd cli &&\ngo build -o bin/${command} . &&\nexport PATH="$PWD/bin:$PATH"` },
      { key: 'connect', command: buildCLIConnectCommand(apiBaseUrl, origin, command) },
      { key: 'verify', command: `${command} doctor\n${command} kb list` },
    ],
    examples: [
      {
        key: 'commands',
        command: [
          `${command} doc upload ./document.pdf --kb "KB_ID"`,
          `${command} search chunks "query" --kb "KB_ID"`,
          `${command} chat "question" --kb "KB_ID" --format text`,
          `${command} agent list`,
        ].join('\n'),
      },
      {
        key: 'mcp',
        command: JSON.stringify({
          mcpServers: { [OCTO_ID]: { command, args: ['--profile', OCTO_ID, 'mcp', 'serve'] } },
        }, null, 2),
      },
    ],
  }
}
