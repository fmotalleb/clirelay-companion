package localapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/quota"
)

func TestAPIRequiresTokenAndServesCachedSnapshots(t *testing.T) {
	const addr = "127.0.0.1:18765"
	const token = "synthetic-local-token"
	api := &API{}
	stopped := false
	handler := api.handler(addr, token, func() { stopped = true })
	call := func(method, path, host, bearer, origin string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+host+"/api/v1/"+path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	for _, entry := range []struct {
		path, host, token, origin string
		status                    int
	}{
		{"health", addr, "", "", 401}, {"account", addr, "wrong", "", 401},
		{"status", "evil.example", token, "", 403}, {"status", addr, token, "http://evil.example", 403},
		{"quota", addr, token, "", 503},
	} {
		if got := call("GET", entry.path, entry.host, entry.token, entry.origin).Code; got != entry.status {
			t.Fatalf("%s returned %d, want %d", entry.path, got, entry.status)
		}
	}
	api.Publish(View{Snapshot: &quota.Snapshot{At: time.Now(), Buckets: []quota.Bucket{}}, Stale: true})
	response := call("GET", "quota", addr, token, "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"stale":true`) {
		t.Fatal(response.Body.String())
	}
	if got := call("POST", "control/stop", addr, token, "").Code; got != 202 || !stopped {
		t.Fatal("authorized stop failed")
	}
}
