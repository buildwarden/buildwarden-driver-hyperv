//go:build !windows

package main

import "errors"

// The probe runs in a Windows guest; elsewhere it says so in each answer.

var errNotWindows = errors.New("the probe runs only in a Windows guest")

func serialPorts() ([]string, string) { return nil, errNotWindows.Error() }

func hvDial(string) error { return errNotWindows }

func writeMarkers() (written, failed []string) {
	return nil, []string{errNotWindows.Error()}
}

func seenMarkers() []string { return []string{} }
