package mcp

import "github.com/hamzahraihan/antakarsa/internal/contract"

// DefaultProtocolVersion is the MCP protocol version advertised when a client
// does not send one.
const DefaultProtocolVersion = "2025-06-18"

// Initialize builds the result of the initialize method. The client's version
// is echoed when present so a host can negotiate the version it expects.
func Initialize(clientVersion string) map[string]any {
	version := clientVersion
	if version == "" {
		version = DefaultProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    capabilities(),
		"serverInfo": map[string]any{
			"name":    "antakarsa",
			"version": contract.BinaryVersion,
		},
		"instructions": "Antakarsa tools operate on isolated git worktrees. Use wait to block until tasks finish instead of polling their status.",
	}
}

// Discover builds the result of server/discover, the modern discovery method.
func Discover() map[string]any {
	return map[string]any{
		"resultType":        "complete",
		"supportedVersions": []string{DefaultProtocolVersion},
		"capabilities":      capabilities(),
		"_meta": map[string]any{
			"io.modelcontextprotocol/serverInfo": map[string]any{
				"name":    "antakarsa",
				"version": contract.BinaryVersion,
			},
		},
	}
}

// Ping builds the empty result returned for ping.
func Ping() map[string]any {
	return map[string]any{}
}

func capabilities() map[string]any {
	return map[string]any{
		"tools":     map[string]any{"listChanged": false},
		"resources": map[string]any{"subscribe": false, "listChanged": false},
	}
}
