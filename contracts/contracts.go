// Package contracts embeds the published JSON contracts so runtime validation
// reads the same file producers and fixtures are tested against.
package contracts

import _ "embed"

//go:embed investigation-evidence-v1.schema.json
var InvestigationEvidenceV1Schema []byte

//go:embed trace-attribute-deviations-v1.schema.json
var TraceAttributeDeviationsV1Schema []byte

//go:embed trace-waterfall-v1.schema.json
var TraceWaterfallV1Schema []byte
