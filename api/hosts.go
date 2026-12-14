package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/kakwa/strangsible/controller/ssh"
	"github.com/kakwa/strangsible/model"
	"github.com/labstack/echo/v5"
)

// patchOperation is one RFC 6902 operation, the request body model of the
// host key decision endpoint. The body is an array of these; the patch is
// applied to a document that only has the `status` and `fingerprint` fields,
// so a result touching anything else is rejected.
type patchOperation struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value string `json:"value"`
}

type hostStatusResponse struct {
	Status string `json:"status"`
	Host   string `json:"host"`
}

// The concrete list response types named in the OpenAPI annotations; swag
// does not resolve generic types in @Success declarations.
type hostListResponse struct {
	Data  []store.HostRecord `json:"data"`
	Links listLinks          `json:"_links"`
}

type hostRunListResponse struct {
	Data  []store.HostRunRecord `json:"data"`
	Links listLinks             `json:"_links"`
}

type hostKeyListResponse struct {
	Data  []ssh.HostKey `json:"data"`
	Links listLinks     `json:"_links"`
}

// syntheticHostRun represents a host-scoped run that has no per-host recap
// yet. The run's host limit is the only evidence linking it to the host.
func syntheticHostRun(run store.RunRecord, host string) store.HostRunRecord {
	status := run.State
	if status == "" || status == store.RunStateCompleted {
		status = map[bool]string{true: "ok", false: "failed"}[run.Success]
	}
	return store.HostRunRecord{
		RunID: run.ID, Project: run.Project, Playbook: run.Playbook,
		Host: host, StartedAt: run.StartedAt,
		DurationMS: run.DurationMS, ExitCode: run.ExitCode,
		Success: run.Success, Status: status,
	}
}

// mergeLatestRun keeps the newest recap for both the whole host and its
// playbook. Host lists use it to fold in host-scoped runs from the runs table.
func mergeLatestRun(record *store.HostRecord, run store.HostRunRecord) {
	if record.LastRuns == nil {
		record.LastRuns = make(map[string]store.HostRunRecord)
	}
	if current, ok := record.LastRuns[run.Playbook]; !ok || run.RunID > current.RunID {
		record.LastRuns[run.Playbook] = run
	}
	if record.LastRun == nil || run.RunID > record.LastRun.RunID {
		latest := run
		record.LastRun = &latest
	}
}

// ListHosts godoc
//
// @ID      get_projects_project_hosts
// @Summary Hosts of this project
// @Tags    hosts
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Param   match query string false "Case-insensitive substring match on host name"
// @Param   group query string false "Only hosts that carry this inventory group"
// @Success 200 {object} hostListResponse "Hosts"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/hosts [get]
func (s *Server) ListHosts(c *echo.Context) error {
	r := c.Request()
	t, err := s.requireProject(c)
	if err != nil {
		return err
	}
	hosts, err := s.ctl.Store.ListHosts(r.Context())
	if err != nil {
		return errInternal(err)
	}
	group := r.URL.Query().Get("group")
	filtered := make([]store.HostRecord, 0, len(hosts))
	for _, h := range hosts {
		if h.Project == t.Name &&
			matchFilter(r, h.Name) && hostGroupMatch(h.Groups, group) {
			filtered = append(filtered, h)
		}
	}
	// Host-scoped runs can be visible before their per-host recap is saved.
	// Fold those into the same last_run payload so clients do not have to
	// probe every host separately.
	allRuns, err := s.ctl.Store.ListRuns(r.Context(), 0)
	if err != nil {
		return errInternal(err)
	}
	byName := make(map[string]int, len(filtered))
	for i := range filtered {
		byName[filtered[i].Name] = i
	}
	for _, run := range allRuns {
		if run.Limit == "" || run.Project != t.Name {
			continue
		}
		pos, ok := byName[run.Limit]
		if !ok {
			continue
		}
		synthetic := syntheticHostRun(run, run.Limit)
		if current, exists := filtered[pos].LastRuns[synthetic.Playbook]; exists &&
			current.RunID >= synthetic.RunID {
			continue
		}
		mergeLatestRun(&filtered[pos], synthetic)
	}
	page, err := paginate(r, filtered, defaultListLimit,
		func(h store.HostRecord) cursorKey { return stringKey(h.Name) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, hostListResponse(page))
}

// hostGroupMatch reports whether a host carries the requested inventory
// group. An empty group (no filter) matches every host.
func hostGroupMatch(hostGroups []string, group string) bool {
	if group == "" {
		return true
	}
	for _, g := range hostGroups {
		if g == group {
			return true
		}
	}
	return false
}

// HostRuns godoc
//
// @ID      get_playbooks_playbook_hosts_host_runs
// @Summary Run history of one host for one playbook
// @Tags    hosts
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   playbook path string true "Playbook (job) name from .strangsible.yml"
// @Param   host path string true "Inventory host name"
// @Param   limit query int false "Maximum number of entries" default(10)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} hostRunListResponse "Host runs"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project or playbook"
// @Failure 500 {object} apiError "store error"
// @Router  /api/v1/projects/{project}/playbooks/{playbook}/hosts/{host}/runs [get]
func (s *Server) HostRuns(c *echo.Context) error {
	r := c.Request()
	if err := s.requirePlaybook(c); err != nil {
		return err
	}
	project, playbook := c.Param("project"), c.Param("playbook")
	// The store returns runs of this host across every project, newest
	// first. Fetch them all, apply the route's scope and paginate afterwards:
	// a global store limit would hide matching runs behind newer runs of
	// another project or playbook.
	runs, err := s.ctl.Store.HostRuns(r.Context(), c.Param("host"), 0)
	if err != nil {
		return errInternal(err)
	}
	filtered := make([]store.HostRunRecord, 0, len(runs))
	for _, run := range runs {
		if run.Project == project && run.Playbook == playbook {
			filtered = append(filtered, run)
		}
	}
	// A host-scoped manual run has no per-host recap until it finishes, but
	// its stored limit already identifies the host. Include those queued runs
	// so the run list and detail endpoint agree as soon as the POST returns.
	allRuns, err := s.ctl.Store.ListRuns(r.Context(), 0)
	if err != nil {
		return errInternal(err)
	}
	seen := make(map[uint64]bool, len(filtered))
	for _, run := range filtered {
		seen[run.RunID] = true
	}
	for _, run := range allRuns {
		if seen[run.ID] || run.Project != project || run.Playbook != playbook ||
			run.Limit != c.Param("host") {
			continue
		}
		filtered = append(filtered, syntheticHostRun(run, c.Param("host")))
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].RunID > filtered[j].RunID })
	page, err := paginate(r, filtered, 10,
		func(run store.HostRunRecord) cursorKey { return numericKey(run.RunID) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, hostRunListResponse(page))
}

// ListHostKeys godoc
//
// @ID      get_projects_project_hostkeys
// @Summary SSH host keys of a project awaiting a trust decision
// @Tags    ssh
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   limit query int false "Maximum number of entries" default(50)
// @Param   cursor query string false "Opaque pagination cursor"
// @Success 200 {object} hostKeyListResponse "Host keys awaiting a decision"
// @Failure 400 {object} apiError "invalid limit or cursor"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 404 {object} apiError "unknown project"
// @Router  /api/v1/projects/{project}/hostkeys [get]
func (s *Server) ListHostKeys(c *echo.Context) error {
	r := c.Request()
	if _, err := s.requireProject(c); err != nil {
		return err
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	records, err := s.ctl.Store.ListHostKeys(r.Context(), id)
	if err != nil {
		return errInternal(err)
	}
	// Approved keys are out of scope: only the keys that still need an
	// operator decision (pending or rejected) are listed.
	keys := make([]ssh.HostKey, 0, len(records))
	for _, rec := range records {
		if rec.Status == store.HostKeyApproved {
			continue
		}
		keys = append(keys, ssh.HostKey{
			Host:        rec.Host,
			Fingerprint: rec.Fingerprint,
			PublicKey:   rec.PublicKey,
			Status:      rec.Status,
			FirstSeen:   rec.FirstSeen,
		})
	}
	page, err := paginate(r, keys, defaultListLimit,
		func(k ssh.HostKey) cursorKey { return stringKey(k.Host + "\x00" + k.Fingerprint) })
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, hostKeyListResponse(page))
}

// PatchHost godoc
//
// @ID      patch_projects_project_hosts_host
// @Summary Approve or reject a host's pending SSH key with JSON Patch
// @Tags    ssh
// @Produce json
// @Security sessionCookie
// @Security userBearer
// @Param   project path string true "Project (project) name"
// @Param   host path string true "Inventory host name"
// @Param   request body []patchOperation true "JSON Patch operations on /status and /fingerprint"
// @Success 200 {object} hostStatusResponse "Updated"
// @Failure 400 {object} apiError "invalid patch or status, or SSH approval disabled"
// @Failure 401 {object} apiError "not authenticated"
// @Failure 403 {object} apiError "access denied"
// @Failure 404 {object} apiError "no pending key or unknown project"
// @Failure 409 {object} apiError "fingerprint mismatch"
// @Router  /api/v1/projects/{project}/hosts/{host} [patch]
func (s *Server) PatchHost(c *echo.Context) error {
	r := c.Request()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errInvalidJSONPatch("cannot read request body")
	}
	// The body must be the documented request shape: an array of operations
	// with string op, path and value. The library then enforces the RFC 6902
	// path and operation rules on the same body.
	var ops []patchOperation
	if err := json.Unmarshal(body, &ops); err != nil {
		return errInvalidJSONPatch(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	// The patch is applied to the host's decision document: the two fields
	// this endpoint sets. The result may still not contain any other field.
	patch, err := jsonpatch.DecodePatch(body)
	if err != nil {
		return errInvalidJSONPatch(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	updated, err := patch.Apply([]byte(`{"status":"","fingerprint":""}`))
	if err != nil {
		return errInvalidJSONPatch(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	var fields map[string]any
	if err := json.Unmarshal(updated, &fields); err != nil {
		return errInvalidJSONPatch(fmt.Sprintf("invalid JSON Patch: %v", err))
	}
	for key := range fields {
		if key != "status" && key != "fingerprint" {
			return errInvalidJSONPatch(fmt.Sprintf("unsupported JSON Patch path %q", "/"+key))
		}
	}
	status, _ := fields["status"].(string)
	fingerprint, _ := fields["fingerprint"].(string)
	if status != "approved" && status != "rejected" {
		return errInvalidJSONPatch("status must be \"approved\" or \"rejected\"")
	}
	if s.ctl.SSH == nil {
		return errSSHApprovalDisabled()
	}
	id, err := s.ctl.Store.ProjectID(r.Context(), c.Param("project"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errUnknownProject(c.Param("project"))
		}
		return errInternal(err)
	}
	host := c.Param("host")
	if status == "approved" {
		err = s.ctl.Store.ApproveHostKey(r.Context(), id, host, fingerprint)
	} else {
		err = s.ctl.Store.RejectHostKey(r.Context(), id, host)
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNoPendingHostKey):
			return errNoPendingHostKey(host)
		case errors.Is(err, store.ErrHostKeyFingerprintMismatch):
			return errConflict(err.Error())
		default:
			return errInternal(err)
		}
	}
	return c.JSON(http.StatusOK, hostStatusResponse{Status: status, Host: host})
}
