// Command holdplugin is a plugin for the end-to-end test: it keeps every job
// until POST /finish, so the test can look at a file while it is held.
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
)

type job struct {
	ID         string `json:"id"`
	ReplyToken string `json:"reply_token"`
}

func main() {
	base, listen := os.Args[1], os.Args[2]
	var mu sync.Mutex
	var held []job
	http.HandleFunc("POST /jobs", func(w http.ResponseWriter, r *http.Request) {
		mt, _ := r.MultipartReader()
		for {
			p, err := mt.NextPart()
			if err != nil {
				break
			}
			if p.FormName() == "job" {
				var j job
				if json.NewDecoder(p).Decode(&j) == nil {
					mu.Lock()
					held = append(held, j)
					mu.Unlock()
				}
			}
			_, _ = io.Copy(io.Discard, p)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	http.HandleFunc("GET /settings", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"settings":[]}`)) })
	http.HandleFunc("POST /finish", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		jobs := held
		held = nil
		mu.Unlock()
		for _, j := range jobs {
			req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/plugin/jobs/"+j.ID+"/complete", bytes.NewReader([]byte(`{}`)))
			req.Header.Set("Authorization", "Bearer "+j.ReplyToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil || resp.StatusCode != http.StatusNoContent {
				http.Error(w, "complete failed", http.StatusBadGateway)
				return
			}
			resp.Body.Close()
		}
	})
	log.Fatal(http.ListenAndServe(listen, nil))
}
