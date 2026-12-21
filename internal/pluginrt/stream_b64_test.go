// Tests that http.stream with b64:true delivers a binary body (audio) as
// concatenatable base64 chunks, so no byte is corrupted by UTF-8 decoding.
package pluginrt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestStreamB64DeliversBinaryAsBase64 serves bytes that are not valid UTF-8
// and checks the plugin receives base64 pieces that concatenate into one valid
// base64 string decoding back to the original bytes.
func TestStreamB64DeliversBinaryAsBase64(t *testing.T) {
	eng := newTestEngine(t)

	// 100 KiB of non-UTF-8 bytes (0xFF is never valid UTF-8), deliberately not
	// a multiple of 3 so the carry path is exercised.
	payload := make([]byte, 100*1024+1)
	for i := range payload {
		payload[i] = byte(0xFF - i%251)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dest := destFromServer(t, srv.URL)
	code := `
export async function binOp(req, ctx) {
  let seen = "";
  const summary = await http.stream({ method: "GET", url: req.url + "/audio", b64: true }, async (chunk) => {
    seen += chunk;
  });
  return { status: summary.status, bytes: summary.bytes, seen };
}`

	resp, err := eng.Call(context.Background(), Call{
		PluginID:   "b64-plugin",
		InstanceID: "inst-b64",
		Code:       code,
		Operation:  "binOp",
		Request:    map[string]any{"url": srv.URL},
		Permissions: Permissions{
			Helpers:      []string{"http"},
			Destinations: []ApprovedDestination{dest},
		},
	})
	if err != nil {
		t.Fatalf("b64 stream Call failed: %v", err)
	}
	var out struct {
		Status int    `json:"status"`
		Bytes  int    `json:"bytes"`
		Seen   string `json:"seen"`
	}
	if err := json.Unmarshal(resp.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Status != 200 {
		t.Fatalf("status = %d, want 200", out.Status)
	}
	if out.Bytes != len(payload) {
		t.Fatalf("bytes = %d, want %d", out.Bytes, len(payload))
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(out.Seen)
	if err != nil {
		t.Fatalf("concatenated chunks are not one valid strict base64 string: %v (len %d)", err, len(out.Seen))
	}
	if len(decoded) != len(payload) {
		t.Fatalf("decoded %d bytes, want %d", len(decoded), len(payload))
	}
	for i := range payload {
		if decoded[i] != payload[i] {
			t.Fatalf("byte %d = %#x, want %#x: binary was corrupted", i, decoded[i], payload[i])
		}
	}
}
