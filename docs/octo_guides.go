package docs

import "embed"

// OctoGuides contains public product guidance only. Operational records
// and local deployment notes are not sources for the assistant.
//
//go:embed product/configuration.md product/knowledge-ops.md product/datasources.md product/im-sandbox.md product/getting-started.md product/features-reference.md product/api-reference.md product/clients-and-sdk.md
var OctoGuides embed.FS
