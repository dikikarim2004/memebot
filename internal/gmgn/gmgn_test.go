package gmgn

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrenchesRequestAndResponse(t *testing.T) {
	var gotBody map[string]any
	var gotQuery, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/trenches" {
			t.Errorf("method/path %s %s", r.Method, r.URL.Path)
		}
		gotQuery = r.URL.Query().Get("chain") + "|" + r.URL.Query().Get("client_id") + "|" + r.URL.Query().Get("timestamp")
		gotKey = r.Header.Get("X-APIKEY")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &gotBody)
		w.Write([]byte(`{"code":0,"msg":"","data":{"new_creation":[{"address":"A1","symbol":"AAA"}],"pump":[{"address":"P1","symbol":"PPP"}],"completed":[{"address":"C1","symbol":"CCC"}]}}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, APIKey: "k"}
	toks, err := c.Trenches(context.Background(), []string{"near_completion", "completed"})
	if err != nil {
		t.Fatal(err)
	}
	if gotKey != "k" || gotBody["version"] != "v2" || gotBody["near_completion"] == nil || gotBody["completed"] == nil || gotBody["new_creation"] != nil {
		t.Fatalf("body/header salah: %v %v", gotKey, gotBody)
	}
	if q := gotQuery; q[:4] != "sol|" || len(q) < 10 {
		t.Fatalf("query salah: %s", q)
	}
	sec := gotBody["completed"].(map[string]any)
	if sec["launchpad_platform_v2"] != true || sec["limit"].(float64) != 80 {
		t.Fatalf("section salah: %v", sec)
	}
	if len(toks) != 2 || toks[0].Address != "P1" || toks[0].Stage != "near_completion" || toks[1].Stage != "completed" {
		t.Fatalf("hasil salah: %+v", toks)
	}
}
