package schemas

import "embed"

// FS is the embedded set of JSON Schema documents that define the tool
// argument and --json result contract. It is data only; validation lives in
// internal/contract.
//
//go:embed *.json
var FS embed.FS
