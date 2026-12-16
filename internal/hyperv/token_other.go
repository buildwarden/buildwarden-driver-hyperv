//go:build !windows

package hyperv

// readToken has no Windows token to read.
func readToken() tokenInfo {
	return tokenInfo{Scope: "none", Err: "the hyperv driver runs on Windows only"}
}
