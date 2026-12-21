package mcpcmd

import (
	"github.com/spf13/cobra"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	mcpserver "github.com/Tencent/WeKnora/cli/internal/mcp"
)

// NewCmdServe builds `octo-rag mcp serve`. Currently stdio-only; HTTP
// (streamable / SSE) transports may be added later.
func NewCmdServe(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run an MCP server over stdio",
		Long: `Speaks JSON-RPC 2.0 on stdin/stdout to an MCP client. Logs go to
stderr; the data channel is reserved for protocol traffic.

Use the active profile, --profile, or OCTO_RAG_HOST with OCTO_RAG_API_KEY
or OCTO_RAG_TOKEN. The server checks local connection settings before the
MCP handshake and exits with auth.unauthenticated if neither a profile
nor environment credentials are available. It exposes read and chat
tools. Chat requests may create sessions and persist messages.

A JWT session_ask can require human input, tool approval or OAuth.
MCP cannot answer those prompts. The tool returns operation.failed with
detail.interaction_required and the available session and message IDs.
Review the original conversation in Octo. Do not resubmit the request.

To register with your MCP client, add an entry pointing at this binary
under "mcpServers":

    {
      "mcpServers": {
        "octo-rag": {
          "command": "octo-rag",
          "args": ["mcp", "serve"]
        }
      }
    }

Consult your MCP client's documentation for the exact config-file location.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			// Eagerly construct the SDK client. Surfaces auth /
			// configuration problems before any MCP handshake.
			cli, err := f.Client()
			if err != nil {
				return err
			}
			return mcpserver.RunStdio(c.Context(), cli)
		},
	}
	cmdutil.SetAgentHelp(cmd, cmdutil.AgentHelp{
		UsedFor: "run octo-rag as a long-lived MCP (Model Context Protocol) server over stdio for an IDE/host agent",
		Output:  "no stdout payload (JSON-RPC 2.0 protocol traffic); logs go to stderr",
		Examples: []string{
			"octo-rag mcp serve",
		},
		Warnings: []string{
			"this is a long-running stdio server, not a one-shot command — register it in your MCP client (command: octo-rag, args: [mcp, serve])",
			"exits with auth.unauthenticated if no profile or environment credentials are configured",
			"JWT session_ask prompts require human review in the original Octo session. MCP cannot approve or resume them. Do not resend.",
		},
	})
	return cmd
}
