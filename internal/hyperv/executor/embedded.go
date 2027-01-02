//go:build executor

package executor

import _ "embed"

// embedded is the Windows guest executor make executor built from the pinned
// core version. With the tag and no file, the build stops.
//
//go:embed warden-io-windows-amd64.exe
var embedded []byte
