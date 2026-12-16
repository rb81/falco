// Tests for picture content parts and the checks on pictures in requests.
package inference

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestReadContentParts checks plain text, text plus picture, and bad input.
func TestReadContentParts(t *testing.T) {
	var m Message
	if err := readContent(json.RawMessage(`"hi"`), &m); err != nil || m.Content != "hi" || len(m.Images) != 0 {
		t.Fatalf("string content: %#v %v", m, err)
	}
	m = Message{}
	raw := `[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}]`
	if err := readContent(json.RawMessage(raw), &m); err != nil || m.Content != "look" ||
		len(m.Images) != 1 || m.Images[0].MIME != "image/png" || m.Images[0].Data != "QUJD" {
		t.Fatalf("parts: %#v %v", m, err)
	}
	for _, bad := range []string{
		`[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]`,
		`[{"type":"audio"}]`, `5`,
	} {
		if err := readContent(json.RawMessage(bad), &Message{}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// TestValidateImages checks the role, type and count rules for pictures.
func TestValidateImages(t *testing.T) {
	var count, chars int
	ok := Message{Role: RoleUser, Content: "x", Images: []Image{{MIME: "image/jpeg", Data: "QUJD"}}}
	if err := validateImages(ok, 0, &count, &chars); err != nil {
		t.Fatalf("valid picture refused: %v", err)
	}
	for name, m := range map[string]Message{
		"assistant role": {Role: RoleAssistant, Images: ok.Images},
		"svg":            {Role: RoleUser, Images: []Image{{MIME: "image/svg+xml", Data: "QUJD"}}},
		"not base64":     {Role: RoleUser, Images: []Image{{MIME: "image/png", Data: "!!"}}},
		"too big":        {Role: RoleUser, Images: []Image{{MIME: "image/png", Data: strings.Repeat("A", MaxImageChars+4)}}},
	} {
		var c, n int
		if err := validateImages(m, 0, &c, &n); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
