//go:build !tiku_no_builtin_catalog

package catalog

import _ "embed"

//go:embed data/snapshot.json.gz
var builtin []byte

const builtinEmbedded = true
