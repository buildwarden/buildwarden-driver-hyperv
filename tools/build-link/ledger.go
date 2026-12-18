package main

import (
	"encoding/json"
	"net/url"
	"strings"
)

// Ledger is what `warden inspect --json` prints of a build's ledger, as far
// as the program reads it.
type Ledger struct {
	Records []Record `json:"records"`
	Summary struct {
		Valid     bool `json:"valid"`
		SigErrors int  `json:"sig_errors"`
		Unclosed  int  `json:"unclosed"`
	} `json:"summary"`
}

// Record is one ledger record.
type Record struct {
	Type      string         `json:"type"`
	Signature string         `json:"signature"`
	OpenSig   string         `json:"open_sig"`
	Metadata  map[string]any `json:"metadata"`
}

// ParseLedger reads `warden inspect --json`'s output.
func ParseLedger(b []byte) (*Ledger, error) {
	var l Ledger
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// Channel reports whether the ledger opens a channel for u and whether a
// close record ends it.
func (l *Ledger) Channel(u string) (open, closed bool) {
	want, ok := sameURL(u)
	if !ok {
		return false, false
	}
	for _, r := range l.Records {
		got, _ := r.Metadata["url"].(string)
		if r.Type != "open" || got == "" {
			continue
		}
		if g, ok := sameURL(got); !ok || g != want {
			continue
		}
		open = true
		for _, c := range l.Records {
			if c.Type == "close" && c.OpenSig == r.Signature {
				return true, true
			}
		}
	}
	return open, false
}

// sameURL is a URL in one form: scheme, host, the port even when it is the
// scheme's, and a path that is at least "/".
func sameURL(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port +
		path, true
}
