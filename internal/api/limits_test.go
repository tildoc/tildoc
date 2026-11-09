package api_test

import (
	"testing"

	"github.com/tildoc/tildoc/internal/config"
)

func TestOversizedUploads(t *testing.T) {
	ts, _ := liveServerWith(t, "", func(c *config.Config) { c.MaxUploadBytes = 16 })
	alice, sp := aliceClient(t, ts.URL)
	big := "more than sixteen bytes of text"
	var up struct {
		File struct {
			DocumentID string `json:"document_id"`
		} `json:"file"`
	}
	alice.ok("PUT", "/api/v1/folders/"+sp.RootFolderID+"/files?path=a.txt", "small", &up)
	for name, path := range map[string]string{
		"upload":      "/api/v1/folders/" + sp.RootFolderID + "/files?path=b.txt",
		"new version": "/api/v1/documents/" + up.File.DocumentID + "/versions",
	} {
		method := "PUT"
		if name == "new version" {
			method = "POST"
		}
		if code := alice.do(method, path, big, nil); code != 413 {
			t.Errorf("%s: status %d, want 413", name, code)
		}
	}
}

func TestLoginThrottleAnswers429(t *testing.T) {
	ts, _ := liveServer(t, "")
	aliceClient(t, ts.URL)
	c := newClient(t, ts.URL)
	last := 0
	for range 40 {
		last = c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "wrong-password"}, nil)
		if last == 429 {
			return
		}
	}
	t.Fatalf("still %d after 40 failed logins", last)
}
