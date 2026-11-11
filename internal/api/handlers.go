package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/tildoc/tildoc/internal/core"
	"github.com/tildoc/tildoc/internal/version"
)

// routes registers the API and returns the registered patterns (see
// openapi_test.go; registering needs no database).
func (s *Server) routes(mux *http.ServeMux) []string {
	var patterns []string
	h := func(pattern string, handler http.Handler) {
		mux.Handle(pattern, handler)
		patterns = append(patterns, pattern)
	}

	h("GET /api/v1/health", s.public(func(w http.ResponseWriter, r *http.Request) error {
		if err := s.Svc.DB.Ping(r.Context()); err != nil {
			return err
		}
		return writeJSON(w, 200, map[string]string{"status": "ok"})
	}))
	h("GET /api/v1/info", s.public(s.info))
	h("GET /api/v1/openapi.json", s.public(s.openAPI))
	h("GET /api/v1/setup", s.public(s.setupStatus))
	h("POST /api/v1/setup", s.public(s.setup))
	h("POST /api/v1/auth/login", s.public(s.login))
	h("POST /api/v1/auth/logout", s.public(s.logout))
	s.oauthRoutes(h)

	h("GET /api/v1/me", s.authed(s.me))
	h("PATCH /api/v1/me", s.authed(s.updateMe))
	h("POST /api/v1/me/password", s.authed(s.changePassword))
	h("GET /api/v1/me/access-keys", s.authed(s.listAccessKeys))
	h("POST /api/v1/me/access-keys", s.authed(s.createAccessKey))
	h("DELETE /api/v1/me/access-keys/{id}", s.authed(s.revokeAccessKey))
	h("GET /api/v1/me/ssh-keys", s.authed(s.listSSHKeys))
	h("POST /api/v1/me/ssh-keys", s.authed(s.addSSHKey))
	h("DELETE /api/v1/me/ssh-keys/{id}", s.authed(s.deleteSSHKey))

	h("GET /api/v1/users", s.authed(s.listUsers))
	h("POST /api/v1/users", s.authed(s.createUser))
	h("POST /api/v1/users/{id}/approve", s.authed(s.approveUser))
	h("PATCH /api/v1/users/{id}", s.authed(s.updateUser))
	h("DELETE /api/v1/users/{id}", s.authed(s.deleteUser))

	h("GET /api/v1/teams", s.authed(s.listTeams))
	h("POST /api/v1/teams", s.authed(s.createTeam))
	h("GET /api/v1/teams/{id}", s.authed(s.getTeam))
	h("PATCH /api/v1/teams/{id}", s.authed(s.renameTeam))
	h("DELETE /api/v1/teams/{id}", s.authed(s.deleteTeam))
	h("GET /api/v1/teams/{id}/members", s.authed(s.listMembers))
	h("PUT /api/v1/teams/{id}/members/{user}", s.authed(s.setMember))
	h("DELETE /api/v1/teams/{id}/members/{user}", s.authed(s.removeMember))

	h("GET /api/v1/spaces", s.authed(s.listSpaces))
	h("POST /api/v1/spaces", s.authed(s.createSpace))
	h("GET /api/v1/spaces/{id}", s.authed(s.getSpace))
	h("PATCH /api/v1/spaces/{id}", s.authed(s.updateSpace))
	h("DELETE /api/v1/spaces/{id}", s.authed(s.deleteSpace))
	h("GET /api/v1/spaces/{id}/tree", s.authed(s.spaceTree))
	h("GET /api/v1/spaces/{id}/external", s.authed(s.listExternal))
	h("PUT /api/v1/spaces/{id}/external/{source}/{ref}", s.authed(s.putExternal))
	h("GET /api/v1/spaces/{id}/external/{source}/{ref}", s.authed(s.getExternal))
	h("DELETE /api/v1/spaces/{id}/external/{source}/{ref}", s.authed(s.deleteExternal))
	h("GET /api/v1/spaces/{id}/grants", s.authed(s.listGrants))
	h("POST /api/v1/spaces/{id}/grants", s.authed(s.setGrant))
	h("DELETE /api/v1/spaces/{id}/grants/{grant}", s.authed(s.deleteGrant))
	h("POST /api/v1/spaces/{id}/transfer", s.authed(s.transferSpace))
	h("PATCH /api/v1/spaces/{id}/settings", s.authed(s.updateSpaceSettings))
	h("GET /api/v1/spaces/{id}/share-links", s.authed(s.listSpaceLinks))
	h("GET /api/v1/documents/{id}/grants", s.authed(s.listDocGrants))
	h("POST /api/v1/documents/{id}/grants", s.authed(s.setDocGrant))
	h("DELETE /api/v1/documents/{id}/grants/{grant}", s.authed(s.deleteDocGrant))
	h("GET /api/v1/documents/{id}/share-links", s.authed(s.listDocLinks))
	h("POST /api/v1/share-links", s.authed(s.createLink))
	h("DELETE /api/v1/share-links/{id}", s.authed(s.revokeLink))
	h("GET /api/v1/shared", s.authed(s.sharedFiles))
	h("GET /api/v1/shared/spaces", s.authed(s.sharedSpaces))
	h("GET /api/v1/permissions", s.authed(s.permissionCatalogue))
	h("GET /api/v1/roles", s.authed(s.listRoles))
	h("POST /api/v1/roles", s.authed(s.createRole))
	h("PATCH /api/v1/roles/{id}", s.authed(s.updateRole))
	h("DELETE /api/v1/roles/{id}", s.authed(s.deleteRole))
	h("GET /api/v1/instance/grants", s.authed(s.listInstanceGrants))
	h("POST /api/v1/instance/grants", s.authed(s.setInstanceGrant))
	h("DELETE /api/v1/instance/grants/{grant}", s.authed(s.deleteInstanceGrant))
	h("GET /api/v1/me/api-keys", s.authed(s.listAPIKeys))
	h("POST /api/v1/me/api-keys", s.authed(s.createAPIKey))
	h("GET /api/v1/admin/plugins", s.authed(s.listPlugins))
	h("PATCH /api/v1/admin/plugins/{name}", s.authed(s.updatePlugin))
	h("POST /api/v1/admin/plugins/{name}/rerun", s.authed(s.rerunPlugin))
	h("GET /api/v1/spaces/{id}/plugins", s.authed(s.listSpacePlugins))
	h("PUT /api/v1/spaces/{id}/plugins/{plugin}", s.authed(s.setSpacePlugin))
	h("GET /api/v1/documents/{id}/steps", s.authed(s.documentSteps))
	h("POST /api/v1/documents/{id}/release", s.authed(s.releaseDocument))
	h("PUT /api/v1/plugin/jobs/{id}/version", s.pluginAuth(s.jobVersion))
	h("PUT /api/v1/plugin/jobs/{id}/variants/{kind}", s.pluginAuth(s.jobVariant))
	h("GET /api/v1/plugins/labels", s.authed(s.pluginLabels))
	h("POST /api/v1/plugin/jobs/{id}/complete", s.pluginAuth(s.completeJob))
	h("POST /api/v1/plugin/jobs/{id}/fail", s.pluginAuth(s.failJob))
	h("PATCH /api/v1/me/api-keys/{id}", s.authed(s.updateAPIKey))
	h("DELETE /api/v1/me/api-keys/{id}", s.authed(s.revokeAPIKey))
	h("POST /api/v1/me/drop-in-keys", s.authed(s.createDropInKey))
	h("PUT /api/v1/drop/{name}", s.authed(s.dropIn))
	s.publicRoutes(h)

	h("POST /api/v1/folders", s.authed(s.createFolder))
	h("GET /api/v1/folders/{id}", s.authed(s.getFolder))
	h("PATCH /api/v1/folders/{id}", s.authed(s.moveFolder))
	h("DELETE /api/v1/folders/{id}", s.authed(s.deleteFolder))
	h("POST /api/v1/folders/{id}/copy", s.authed(s.copyFolder))
	h("PUT /api/v1/folders/{id}/files", s.authed(s.upload))
	h("POST /api/v1/folders/{id}/new-file", s.authed(s.newFile))

	h("GET /api/v1/files/{id}", s.authed(s.getFile))
	h("PATCH /api/v1/files/{id}", s.authed(s.moveFile))
	h("DELETE /api/v1/files/{id}", s.authed(s.deleteFile))
	h("POST /api/v1/files/{id}/copy", s.authed(s.copyFile))
	h("GET /api/v1/files/{id}/content", s.authed(s.fileContent))
	h("POST /api/v1/links", s.authed(s.addLink))

	h("GET /api/v1/documents/{id}", s.authed(s.getDocument))
	h("GET /api/v1/documents/{id}/content", s.authed(s.documentContent))
	h("GET /api/v1/documents/{id}/text", s.authed(s.documentText))
	h("POST /api/v1/documents/{id}/versions", s.authed(s.addVersion))
	h("POST /api/v1/documents/{id}/versions/{v}/restore", s.authed(s.restoreVersion))
	h("DELETE /api/v1/documents/{id}/versions/{v}", s.authed(s.purgeVersion))
	h("PATCH /api/v1/documents/{id}/versions/{v}", s.authed(s.renameVersion))
	h("GET /api/v1/documents/{id}/changes", s.authed(s.documentChanges))
	h("GET /api/v1/documents/{id}/events", s.authed(s.documentEvents))
	h("GET /api/v1/documents/{id}/events/{event}/publication", s.authed(s.renameHolders))
	h("PUT /api/v1/documents/{id}/events/{event}/publication", s.authed(s.publishRename))
	h("GET /api/v1/documents/{id}/changes/{ref}/content", s.authed(s.changeContent))
	h("POST /api/v1/documents/{id}/changes/{ref}/adopt", s.authed(s.adoptChange))
	h("POST /api/v1/documents/{id}/changes/{ref}/request", s.authed(s.requestChange))
	h("POST /api/v1/documents/{id}/changes/seen", s.authed(s.historySeen))
	h("POST /api/v1/documents/changed-elsewhere", s.authed(s.changedElsewhere))
	h("GET /api/v1/documents/{id}/versions/{v}/publication", s.authed(s.changeHolders))
	h("PUT /api/v1/documents/{id}/versions/{v}/publication", s.authed(s.publishChange))
	h("GET /api/v1/me/requests", s.authed(s.changeInbox))
	h("POST /api/v1/me/requests/seen", s.authed(s.requestsSeen))
	h("POST /api/v1/me/requests/{id}/grant", s.authed(s.grantRequest))
	h("POST /api/v1/me/requests/{id}/decline", s.authed(s.declineRequest))
	h("DELETE /api/v1/me/requests/{id}", s.authed(s.withdrawRequest))
	h("GET /api/v1/admin/audit", s.authed(s.auditEvents))
	h("POST /api/v1/documents/{id}/reprocess", s.authed(s.reprocess))
	h("PUT /api/v1/documents/{id}/text", s.authed(s.saveText))
	h("POST /api/v1/documents/{id}/edit-lease", s.authed(s.acquireEditLease))
	h("PUT /api/v1/documents/{id}/edit-lease", s.authed(s.renewEditLease))
	h("DELETE /api/v1/documents/{id}/edit-lease", s.authed(s.releaseEditLease))
	s.officeRoutes(h)
	h("POST /api/v1/documents/{id}/tags", s.authed(s.tagDocument))
	h("DELETE /api/v1/documents/{id}/tags/{tag}", s.authed(s.untagDocument))

	h("GET /api/v1/tags", s.authed(s.listTags))
	h("POST /api/v1/tags", s.authed(s.createTag))
	h("PATCH /api/v1/tags/{id}", s.authed(s.updateTag))
	h("DELETE /api/v1/tags/{id}", s.authed(s.deleteTag))
	h("POST /api/v1/tags/{id}/merge", s.authed(s.mergeTag))

	h("GET /api/v1/collections", s.authed(s.listCollections))
	h("POST /api/v1/collections", s.authed(s.createCollection))
	h("GET /api/v1/collections/{id}", s.authed(s.getCollection))
	h("PATCH /api/v1/collections/{id}", s.authed(s.updateCollection))
	h("DELETE /api/v1/collections/{id}", s.authed(s.deleteCollection))
	h("POST /api/v1/collections/{id}/items", s.authed(s.addCollectionItems))
	h("DELETE /api/v1/collections/{id}/items/{doc}", s.authed(s.removeCollectionItem))

	h("POST /api/v1/bulk/move", s.authed(s.bulkMove))
	h("POST /api/v1/bulk/delete", s.authed(s.bulkDelete))
	h("POST /api/v1/bulk/restore-original", s.authed(s.bulkRestoreOriginal))

	h("GET /api/v1/search", s.authed(s.search))
	h("GET /api/v1/events", s.authed(s.events))

	h("GET /api/v1/trash", s.authed(s.listTrash))
	h("DELETE /api/v1/trash", s.authed(s.emptyTrash))
	h("POST /api/v1/trash/{id}/restore", s.authed(s.restoreTrash))
	h("DELETE /api/v1/trash/{id}", s.authed(s.purgeTrash))

	h("GET /api/v1/imports", s.authed(s.listImports))
	h("POST /api/v1/imports", s.authed(s.createImport))

	h("GET /api/v1/admin/stats", s.authed(s.adminStats))
	h("GET /api/v1/admin/backups", s.authed(s.listBackups))
	h("POST /api/v1/admin/backups", s.authed(s.startBackup))
	h("DELETE /api/v1/admin/backups/{id}", s.authed(s.deleteBackup))
	h("GET /api/v1/admin/settings", s.authed(s.getSettings))
	h("PATCH /api/v1/admin/settings", s.authed(s.updateSettings))

	h("GET /api/v1/spaces/{id}/export", s.authed(s.export("space")))
	h("GET /api/v1/folders/{id}/export", s.authed(s.export("folder")))
	h("GET /api/v1/collections/{id}/export", s.authed(s.export("collection")))
	h("POST /api/v1/transfers", s.authed(s.createTransfer))
	h("GET /api/v1/transfers", s.authed(s.listTransfers))
	h("GET /api/v1/transfers/{id}", s.authed(s.getTransfer))
	h("POST /api/v1/admin/reprocess", s.authed(s.adminReprocess))

	mux.Handle("/api/", s.public(func(w http.ResponseWriter, r *http.Request) error {
		return &core.Error{Kind: core.ErrNotFound, Msg: "no such endpoint"}
	}))
	return patterns
}

// ---------------------------------------------------------------- auth

func (s *Server) info(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, 200, map[string]any{
		"name":       "tildoc",
		"public_url": s.Cfg.PublicURL,
		"webdav_url": s.Cfg.PublicURL + "/dav/",
		"s3_url":     s.Cfg.S3PublicURL,
		"s3_region":  s.Cfg.S3Region,
		"sftp_addr":  s.Cfg.SFTPPublicAddr,
	})
}

func (s *Server) setupStatus(w http.ResponseWriter, r *http.Request) error {
	need, err := s.Svc.NeedsSetup(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]bool{"needs_setup": need})
}

type credentials struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var c credentials
	if err := readJSON(r, &c); err != nil {
		return err
	}
	if _, err := s.Svc.SetupAdmin(r.Context(), c.Username, c.Password, c.DisplayName); err != nil {
		return err
	}
	return s.startSession(w, r, c.Username, c.Password)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var c credentials
	if err := readJSON(r, &c); err != nil {
		return err
	}
	return s.startSession(w, r, c.Username, c.Password)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, username, password string) error {
	ip := ClientIP(r, s.Cfg.TrustedProxies)
	keys := []string{"ip:" + ip, "login:" + strings.ToLower(username)}
	if !s.Limiter.Allowed(keys...) {
		return &core.Error{Kind: core.ErrTooMany, Msg: "too many failed attempts, try again later"}
	}
	p, err := s.Svc.Authenticate(r.Context(), username, password)
	if err != nil {
		s.Limiter.Fail(keys...)
		return err
	}
	s.Limiter.Success(keys[1])
	tok, exp, err := s.Svc.CreateSession(r.Context(), p)
	if err != nil {
		return err
	}
	s.setSessionCookie(w, tok, exp)
	u, err := s.Svc.GetUser(r.Context(), p.UserID)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"user": u, "token": tok, "expires_at": exp})
}

func (s *Server) setSessionCookie(w http.ResponseWriter, tok string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: tok, Path: "/", Expires: exp, HttpOnly: true,
		Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteStrictMode})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(SessionCookie); err == nil {
		if err := s.Svc.DeleteSession(r.Context(), c.Value); err != nil {
			return err // the session must really end
		}
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		if err := s.Svc.DeleteSession(r.Context(), strings.TrimPrefix(h, "Bearer ")); err != nil {
			return err
		}
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: s.Cfg.CookieSecure, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// meResponse is the caller's own account including preferences.
type meResponse struct {
	*core.User
	Prefs               core.Prefs `json:"prefs"`
	Version             string     `json:"version"`              // only for logged-in users
	InstancePermissions []string   `json:"instance_permissions"` // what the UI may offer for administration
}

func (s *Server) meBody(r *http.Request, u *core.User) (meResponse, error) {
	prefs, err := s.Svc.GetPrefs(r.Context(), u.ID)
	return meResponse{User: u, Prefs: prefs, InstancePermissions: principal(r).Inst.Names(), Version: version.Version}, err
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) error {
	u, err := s.Svc.GetUser(r.Context(), principal(r).UserID)
	if err != nil {
		return err
	}
	body, err := s.meBody(r, u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, body)
}

func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		DisplayName *string           `json:"display_name"`
		Prefs       *core.PrefsUpdate `json:"prefs"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	p := principal(r)
	if body.Prefs != nil {
		if _, err := s.Svc.SetPrefs(r.Context(), p, *body.Prefs); err != nil {
			return err
		}
	}
	u, err := s.Svc.UpdateUser(r.Context(), p, p.UserID, core.UserUpdate{DisplayName: body.DisplayName})
	if err != nil {
		return err
	}
	resp, err := s.meBody(r, u)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, resp)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Old string `json:"old_password"`
		New string `json:"new_password"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	if err := s.Svc.ChangePassword(r.Context(), principal(r), body.Old, body.New); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listAccessKeys(w http.ResponseWriter, r *http.Request) error {
	keys, err := s.Svc.ListAccessKeys(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, keys)
}

func (s *Server) createAccessKey(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Label     string     `json:"label"`
		SpaceID   string     `json:"space_id"`
		ReadOnly  bool       `json:"read_only"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	k, secret, err := s.Svc.CreateAccessKey(r.Context(), principal(r), body.Label, body.SpaceID, body.ReadOnly, body.ExpiresAt)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, map[string]any{"key": k, "secret": secret})
}

func (s *Server) revokeAccessKey(w http.ResponseWriter, r *http.Request) error {
	if err := s.Svc.RevokeAccessKey(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listSSHKeys(w http.ResponseWriter, r *http.Request) error {
	keys, err := s.Svc.ListSSHKeys(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, keys)
}

func (s *Server) addSSHKey(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		PublicKey string `json:"public_key"`
		Label     string `json:"label"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	k, err := s.Svc.AddSSHKey(r.Context(), principal(r), body.PublicKey, body.Label)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, k)
}

func (s *Server) deleteSSHKey(w http.ResponseWriter, r *http.Request) error {
	if err := s.Svc.DeleteSSHKey(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- users

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	users, err := s.Svc.ListUsers(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, users)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		credentials
		IsAdmin bool `json:"is_admin"`
	}
	if err := readJSON(r, &body); err != nil {
		return err
	}
	u, err := s.Svc.CreateUser(r.Context(), principal(r), body.Username, body.Password, body.DisplayName, body.IsAdmin)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, u)
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) error {
	var upd core.UserUpdate
	if err := readJSON(r, &upd); err != nil {
		return err
	}
	u, err := s.Svc.UpdateUser(r.Context(), principal(r), r.PathValue("id"), upd)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) error {
	if err := s.Svc.DeleteUser(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- teams

func (s *Server) listTeams(w http.ResponseWriter, r *http.Request) error {
	t, err := s.Svc.ListTeams(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, t)
}

type nameBody struct {
	Name string `json:"name"`
}

func (s *Server) createTeam(w http.ResponseWriter, r *http.Request) error {
	var b nameBody
	if err := readJSON(r, &b); err != nil {
		return err
	}
	t, err := s.Svc.CreateTeam(r.Context(), principal(r), b.Name)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, t)
}

func (s *Server) getTeam(w http.ResponseWriter, r *http.Request) error {
	t, err := s.Svc.GetTeam(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, t)
}

func (s *Server) renameTeam(w http.ResponseWriter, r *http.Request) error {
	var b nameBody
	if err := readJSON(r, &b); err != nil {
		return err
	}
	if err := s.Svc.RenameTeam(r.Context(), principal(r), r.PathValue("id"), b.Name); err != nil {
		return err
	}
	return s.getTeam(w, r)
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) error {
	if err := s.Svc.DeleteTeam(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) error {
	m, err := s.Svc.ListMembers(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, m)
}

// resolveUser accepts a user id or username.
func (s *Server) resolveUser(r *http.Request, v string) (string, error) {
	if len(v) == 36 && strings.Count(v, "-") == 4 {
		return v, nil
	}
	u, err := s.Svc.UserByName(r.Context(), v)
	if err != nil {
		return "", err
	}
	return u.ID, nil
}

func (s *Server) setMember(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Role string `json:"role"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	uid, err := s.resolveUser(r, r.PathValue("user"))
	if err != nil {
		return err
	}
	if err := s.Svc.SetMember(r.Context(), principal(r), r.PathValue("id"), uid, b.Role); err != nil {
		return err
	}
	return s.listMembers(w, r)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) error {
	uid, err := s.resolveUser(r, r.PathValue("user"))
	if err != nil {
		return err
	}
	if err := s.Svc.RemoveMember(r.Context(), principal(r), r.PathValue("id"), uid); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- spaces

func (s *Server) listSpaces(w http.ResponseWriter, r *http.Request) error {
	sp, err := s.Svc.ListSpaces(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, sp)
}

func (s *Server) createSpace(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Slug   string `json:"slug"`
		Name   string `json:"name"`
		TeamID string `json:"team_id"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	sp, err := s.Svc.CreateSpace(r.Context(), principal(r), b.Slug, b.Name, b.TeamID)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, sp)
}

func (s *Server) getSpace(w http.ResponseWriter, r *http.Request) error {
	sp, err := s.Svc.GetSpace(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, sp)
}

func (s *Server) updateSpace(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Name *string `json:"name"`
		Slug *string `json:"slug"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	sp, err := s.Svc.UpdateSpace(r.Context(), principal(r), r.PathValue("id"), b.Name, b.Slug)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, sp)
}

func (s *Server) deleteSpace(w http.ResponseWriter, r *http.Request) error {
	if err := s.Svc.DeleteSpace(r.Context(), principal(r), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) spaceTree(w http.ResponseWriter, r *http.Request) error {
	sp, err := s.Svc.GetSpace(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	tree, err := s.Svc.ListFolderTree(r.Context(), principal(r), sp.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, tree)
}

// ---------------------------------------------------------------- imports, admin

func (s *Server) listImports(w http.ResponseWriter, r *http.Request) error {
	im, err := s.Svc.ListImports(r.Context(), principal(r), queryInt(r, "limit", 100))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, im)
}

func (s *Server) createImport(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		SpaceID    string `json:"space_id"`
		ClientRoot string `json:"client_root"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	im, err := s.Svc.CreateImport(r.Context(), principal(r), b.SpaceID, "web", b.ClientRoot)
	if err != nil {
		return err
	}
	return writeJSON(w, 201, im)
}

func (s *Server) adminStats(w http.ResponseWriter, r *http.Request) error {
	st, err := s.Svc.AdminStats(r.Context(), principal(r))
	if err != nil {
		return err
	}
	return writeJSON(w, 200, st)
}

func (s *Server) adminReprocess(w http.ResponseWriter, r *http.Request) error {
	var b struct {
		Statuses []string `json:"statuses"`
	}
	if err := readJSON(r, &b); err != nil {
		return err
	}
	n, err := s.Svc.ReprocessAll(r.Context(), principal(r), b.Statuses)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]int{"queued": n})
}
