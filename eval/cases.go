// Package fixtures embeds the reviewable regression examples for babel-eval.
package fixtures

import _ "embed"

//go:embed cases.jsonl
var Cases []byte

//go:embed parity_cases.jsonl
var ParityCases []byte

//go:embed proxy_sessions.jsonl
var ProxySessions []byte

//go:embed benchmark_v1.jsonl
var BenchmarkV1 []byte

//go:embed golden_200_ids.json
var Golden200IDs []byte
