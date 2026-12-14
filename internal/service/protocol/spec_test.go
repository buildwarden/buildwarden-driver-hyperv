package protocol

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every example of the specification decodes with the strict decoder: a
// response's strings match their patterns, and a request is one the
// service accepts. The document also states the constants the code holds.
func TestSpecificationExamples(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "specs", "hyperv-service",
		"v3.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	requests, responses := 0, 0
	blocks := strings.Split(doc, "```json\n")
	for _, block := range blocks[1:] {
		example, _, closed := strings.Cut(block, "\n```")
		if !closed || strings.Contains(example, "\n") {
			t.Errorf("an example is not one line: %.60s", example)
			continue
		}
		if strings.Contains(example, `"ok":`) {
			responses++
			resp, err := DecodeResponse([]byte(example))
			if err != nil {
				t.Errorf("%s: %v", example, err)
				continue
			}
			// An example is what the service writes, byte for byte.
			if got := EncodeResponse(resp); string(got) != example+"\n" {
				t.Errorf("the service would write %s, the example is %s", got, example)
			}
			continue
		}
		requests++
		if _, refusal := DecodeRequest([]byte(example)); refusal != nil {
			t.Errorf("%s: %s", example, refusal.Message)
		}
	}
	if requests < 4 || responses < 6 {
		t.Errorf("the document has %d requests and %d responses", requests, responses)
	}

	for _, stated := range []string{
		PipeName, ServiceName, ServiceNAT, NATPrefix, HostIP, BuildSwitchPattern,
		"`0x00120083`", "at most 4096 bytes", "at most 8192 bytes", "at most 1024 bytes",
		"64 switches", "`ensure_network` has 120 seconds and `teardown_network` 60",
		"^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$",
		"^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$", "^[0-9A-Za-z.+-]{1,64}$",
	} {
		if !strings.Contains(doc, stated) {
			t.Errorf("the document does not state %s", stated)
		}
	}
	for _, code := range Codes {
		if !strings.Contains(doc, "| `"+code+"` |") {
			t.Errorf("the document's table of codes has no %s", code)
		}
	}
}
