package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tildoc/tildoc/internal/core"
)

func TestPluginOverREST(t *testing.T) {
	ts, srv := liveServer(t, "")
	alice, sp := aliceClient(t, ts.URL)
	token := "a-plugin-token-of-sufficient-length-1234"
	if err := srv.Svc.Plugins.Register(core.PluginManifest{Name: "rest", Priority: 10, Access: core.AccessHold, Changes: []string{core.ChangeAccess, core.ChangeTags}, Token: token}); err != nil {
		t.Fatal(err)
	}
	if err := srv.Svc.SyncPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}
	admin := newClient(t, ts.URL)
	admin.ok("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "supersecret"}, nil)
	admin.ok("PATCH", "/api/v1/admin/plugins/rest", map[string]any{"enabled": true}, nil)
	if code := alice.do("PATCH", "/api/v1/admin/plugins/rest", map[string]any{"enabled": false}, nil); code != 403 {
		t.Fatalf("not an admin: %d", code)
	}
	var up struct {
		File struct {
			LinkID     string `json:"link_id"`
			DocumentID string `json:"document_id"`
		} `json:"file"`
	}
	alice.ok("PUT", "/api/v1/folders/"+sp.RootFolderID+"/files?path=a.txt", "held content", &up)
	if code := alice.do("GET", "/api/v1/documents/"+up.File.DocumentID+"/content", nil, nil); code != 423 {
		t.Fatalf("held: %d", code)
	}

	call := func(method, path, body, tok string, out any) int {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if out != nil {
			if err := json.Unmarshal(b, out); err != nil {
				t.Fatalf("%s: %s", path, b)
			}
		}
		return resp.StatusCode
	}
	if c := call("POST", "/api/v1/plugin/jobs/claim", "", "wrong", nil); c != 401 {
		t.Fatalf("wrong token: %d", c)
	}
	var jobs []core.StepJob
	if c := call("POST", "/api/v1/plugin/jobs/claim", "", token, &jobs); c != 200 || len(jobs) != 1 {
		t.Fatalf("claim: %d %+v", c, jobs)
	}
	if c := call("GET", jobs[0].ContentPath, "", token, nil); c != 200 {
		t.Fatalf("content: %d", c)
	}
	if c := call("POST", "/api/v1/plugin/jobs/"+jobs[0].ID+"/complete", `{"text":"not declared"}`, token, nil); c != 403 {
		t.Fatalf("undeclared change: %d", c)
	}
	if c := call("POST", "/api/v1/plugin/jobs/"+jobs[0].ID+"/complete", `{"tags":{"add":["Geprüft"]}}`, token, nil); c != 204 {
		t.Fatalf("complete: %d", c)
	}
	if c := call("POST", "/api/v1/plugin/jobs/"+jobs[0].ID+"/complete", `{}`, token, nil); c != 404 {
		t.Fatalf("second complete: %d", c)
	}
	if code := alice.do("GET", "/api/v1/documents/"+up.File.DocumentID+"/content", nil, nil); code != 200 {
		t.Fatalf("released: %d", code)
	}
	var steps []core.StepInfo
	alice.ok("GET", "/api/v1/documents/"+up.File.DocumentID+"/steps", nil, &steps)
	if len(steps) != 2 || steps[0].Plugin != "rest" || steps[0].Status != "done" {
		t.Fatalf("steps %+v", steps)
	}
	var sps []core.SpacePlugin
	alice.ok("GET", "/api/v1/spaces/"+sp.ID+"/plugins", nil, &sps)
	if len(sps) != 2 {
		t.Fatalf("space plugins %+v", sps)
	}
}
