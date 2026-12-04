// Package asktext embeds the shared agent prompt/choice translation table
// used by both the web UI (askText.ts) and the gateway notifier.
package asktext

import _ "embed"

// Data is the raw JSON of askTextData.json.
//
//go:embed askTextData.json
var Data []byte
