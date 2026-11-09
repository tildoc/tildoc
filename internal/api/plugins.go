package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tildoc/tildoc/internal/core"
)

type pluginKey struct{}

// pluginAuth admits the bearer of one job's reply token, for that job only.
func (s *Server) pluginAuth(h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			s.writeError(w, r, core.ErrUnauthorized)
			return
		}
		plugin, err := s.Svc.AuthorizeStep(r.Context(), r.PathValue("id"), strings.TrimSpace(token))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		ctx := context.WithValue(r.Context(), pluginKey{}, plugin)
		if err := h(w, r.WithContext(ctx)); err != nil {
			s.writeError(w, r, err)
		}
	})
}

func pluginOf(r *http.Request) string { return r.Context().Value(pluginKey{}).(string) } //nolint:errcheck // set by pluginAuth

func (s *Server) jobVersion(w http.ResponseWriter, r *http.Request) error {
	s.limitUpload(w, r)
	if err := s.Svc.AddStepVersion(r.Context(), pluginOf(r), r.PathValue("id"), r.Body); err != nil {
		return uploadError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) completeJob(w http.ResponseWriter, r *http.Request) error {
	var c core.StepChanges
	r.Body = http.MaxBytesReader(w, r.Body, 2*core.MaxTextBytes) // results can carry a whole text
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		return &core.Error{Kind: core.ErrInvalid, Msg: "invalid JSON body"}
	}
	if err := s.Svc.CompleteStep(r.Context(), pluginOf(r), r.PathValue("id"), c); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) failJob(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Error string `json:"error"`
		Retry bool   `json:"retry"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if err := s.Svc.FailStep(r.Context(), pluginOf(r), r.PathValue("id"), b.Error, b.Retry); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listPlugins(w http.ResponseWriter, r *http.Request) error {
	l, err := s.Svc.ListPlugins(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, l)
}

func (s *Server) updatePlugin(w http.ResponseWriter, r *http.Request) error {
	var u core.PluginUpdate
	if err := readJSON(r, &u); err != nil {
		return err
	}
	if err := s.Svc.UpdatePlugin(r.Context(), principal(r), r.PathValue("name"), u); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) rerunPlugin(w http.ResponseWriter, r *http.Request) error {
	n, err := s.Svc.RerunPlugin(r.Context(), principal(r), r.PathValue("name"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]int{"queued": n})
}

func (s *Server) listSpacePlugins(w http.ResponseWriter, r *http.Request) error {
	l, err := s.Svc.ListSpacePlugins(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, l)
}

func (s *Server) setSpacePlugin(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		OptedOut bool `json:"opted_out"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if err := s.Svc.SetSpacePluginOptOut(r.Context(), principal(r), r.PathValue("id"), r.PathValue("plugin"), b.OptedOut); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) documentSteps(w http.ResponseWriter, r *http.Request) error {
	l, err := s.Svc.DocumentSteps(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, l)
}

func (s *Server) releaseDocument(w http.ResponseWriter, r *http.Request) error {
	if err := s.Svc.ReleaseDocument(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) jobVariant(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	d := core.Derivation{Kind: r.PathValue("kind"), Engine: q.Get("engine"), Description: q.Get("description"), ProvidesText: q.Get("provides_text") == "1"}
	if raw := q.Get("meta"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &d.Meta); err != nil {
			return &core.Error{Kind: core.ErrInvalid, Msg: "meta must be a JSON object"}
		}
	}
	s.limitUpload(w, r)
	sha, err := s.Svc.AddStepVariant(r.Context(), pluginOf(r), r.PathValue("id"), d, q.Get("input"), r.Body)
	if err != nil {
		return uploadError(err)
	}
	return writeJSON(w, 201, map[string]string{"sha256": sha.Hex()})
}

func (s *Server) pluginLabels(w http.ResponseWriter, r *http.Request) error {
	l, err := s.Svc.PluginLabels(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, 200, l)
}
