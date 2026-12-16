//go:build windows

package hyperv

import "golang.org/x/sys/windows"

// readToken inspects the current process token in-process: elevation, and
// membership of Hyper-V Administrators (the well-known SID S-1-5-32-578).
// On a filtered, non-elevated token the group reads as not a member, which
// is what the process can do.
func readToken() tokenInfo {
	var t tokenInfo
	t.Elevated = windows.GetCurrentProcessToken().IsElevated()
	t.Scope = "current process (non-elevated)"
	if t.Elevated {
		t.Scope = "current process (elevated)"
	}
	sid, err := windows.CreateWellKnownSid(windows.WinBuiltinHyperVAdminsSid)
	if err != nil {
		t.Err = "Hyper-V Administrators SID: " + err.Error()
		return t
	}
	member, err := windows.Token(0).IsMember(sid)
	if err != nil {
		t.Err = "Hyper-V Administrators membership check: " + err.Error()
		return t
	}
	t.HyperVAdmin = member
	return t
}
