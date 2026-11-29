package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Nickpap21/toft/backend/internal/apikey"
	"github.com/Nickpap21/toft/backend/internal/project"
	"github.com/Nickpap21/toft/backend/internal/server"
	"github.com/Nickpap21/toft/backend/internal/service"
	"github.com/Nickpap21/toft/backend/pkg/config"
	"github.com/Nickpap21/toft/backend/pkg/middleware"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Projects A and B of testOrg, a service in A, two in B and one shared by
// the workspace.
const (
	listProjectA  = "00000000-0000-4000-8000-0000000000a1"
	listProjectB  = "00000000-0000-4000-8000-0000000000b1"
	listServiceA  = "00000000-0000-4000-8000-00000000a001"
	listServiceB1 = "00000000-0000-4000-8000-00000000b001"
	listServiceB2 = "00000000-0000-4000-8000-00000000b002"
	listServiceW  = "00000000-0000-4000-8000-00000000c001"
)

type twoProjects struct{ project.Repository }

func (twoProjects) List(context.Context, string) ([]project.Project, error) {
	return []project.Project{{ID: listProjectA, OrgID: testOrg}, {ID: listProjectB, OrgID: testOrg}}, nil
}

type twoProjectsServices struct{ service.Repository }

func (twoProjectsServices) ListWorkspaceServices(context.Context, string) ([]service.WorkspaceService, error) {
	return []service.WorkspaceService{
		{ID: listServiceA, ProjectID: listProjectA},
		{ID: listServiceB1, ProjectID: listProjectB},
		{ID: listServiceB2, ProjectID: listProjectB},
		{ID: listServiceW},
	}, nil
}

// Servers: A's service runs on serverA, B's on serverB, and A's on serverS,
// which another workspace shares with testOrg; serverF is another
// workspace's, not shared.
const (
	listServerA = "00000000-0000-4000-8000-0000000005a1"
	listServerB = "00000000-0000-4000-8000-0000000005b1"
	listServerS = "00000000-0000-4000-8000-0000000005c1"
	listServerF = "00000000-0000-4000-8000-0000000005f1"
)

type twoProjectsServers struct{ server.Repository }

func (twoProjectsServers) ListByOrg(context.Context, string) ([]server.Server, error) {
	return []server.Server{{ID: listServerA, OrgID: testOrg}, {ID: listServerB, OrgID: testOrg}}, nil
}
func (twoProjectsServers) ListSharedWithOrg(context.Context, string) ([]server.SharedServer, error) {
	return []server.SharedServer{{Server: server.Server{ID: listServerS}}}, nil
}
func (twoProjectsServers) ListProvisionWarnings(context.Context, string) (map[string][]string, error) {
	return nil, nil
}
func (twoProjectsServers) ListServerIDsByProjects(_ context.Context, projectIDs []string) ([]string, error) {
	out := []string{}
	if slices.Contains(projectIDs, listProjectA) {
		out = append(out, listServerA, listServerS)
	}
	if slices.Contains(projectIDs, listProjectB) {
		out = append(out, listServerB)
	}
	return out, nil
}
func (twoProjectsServers) CheckOwnership(_ context.Context, id, _ string) (bool, error) {
	return id == listServerA || id == listServerB, nil
}
func (twoProjectsServers) GetShare(_ context.Context, id, orgID string) (*server.Share, error) {
	if id == listServerS {
		return &server.Share{OrgID: orgID, CPUCores: 1, MemoryMB: 512}, nil
	}
	return nil, server.ErrNoShare
}

// GetByID: on the agent with none connected, so the live figures fail
// before anything is dialled.
func (twoProjectsServers) GetByID(_ context.Context, id string) (*server.Server, error) {
	org := testOrg
	if id == listServerS {
		org = "other"
	}
	return &server.Server{ID: id, OrgID: org, Connection: server.ConnectionAgent, AgentKey: "pinned", Port: -1}, nil
}

// serverAllocations: another workspace's project on every server.
type serverAllocations struct{}

func (serverAllocations) SumAllocatedForServer(context.Context, string) (float64, float64, error) {
	return 1, 512, nil
}
func (serverAllocations) WorkspaceAllocations(context.Context, string) ([]server.WorkspaceAllocation, error) {
	return []server.WorkspaceAllocation{{OrgID: "other", OrgName: "Other", Projects: []string{"secret-project"}, Services: 1}}, nil
}

// listCallers answers the four callers' tokens; the directory, their
// owner's membership.
type listCallers struct {
	*directory
	keys   map[string]middleware.APIKeyIdentity
	agents map[string]middleware.AgentIdentity
}

func (l *listCallers) ValidateAPIKey(_ context.Context, raw string) (middleware.APIKeyIdentity, error) {
	if k, ok := l.keys[raw]; ok {
		return k, nil
	}
	return middleware.APIKeyIdentity{}, errors.New("unknown key")
}

func (l *listCallers) ValidateAgentToken(_ context.Context, raw string) (middleware.AgentIdentity, error) {
	if a, ok := l.agents[raw]; ok {
		return a, nil
	}
	return middleware.AgentIdentity{}, errors.New("unknown token")
}

// workspaceLists are what each caller sees of every list a scoped key or an
// agent connected to some projects reaches that names no project or
// service in its path: a key scoped to B, the same key limited to B1 (K5),
// an agent connected to B (D-100), an agent connected to every project and
// one connected to none.
var workspaceLists = map[string]map[string][]string{
	"GET /api/v1/projects": {
		"key": {listProjectB}, "service key": {listProjectB},
		"agent": {listProjectB}, "every-project agent": {listProjectA, listProjectB}, "no-project agent": {},
	},
	"GET /api/v1/workspace/services": {
		"key": {listServiceB1, listServiceB2}, "service key": {listServiceB1},
		"agent": {listServiceB1, listServiceB2}, "every-project agent": {listServiceA, listServiceB1, listServiceB2, listServiceW},
		"no-project agent": {},
	},
	// The servers their projects' services run on; project keys never reach it.
	"GET /api/v1/servers": {
		"agent": {listServerB}, "every-project agent": {listServerA, listServerB, listServerS}, "no-project agent": {},
	},
}

// capacityRoute is one server's figures, not a list: its case is at the
// end of the test.
const capacityRoute = "GET /api/v1/servers/:serverID/capacity-summary"

// notProjectLists are the other routes such callers reach with no project
// or service in their path, and why none needs narrowing to the caller's
// projects.
var notProjectLists = map[string]string{
	"GET /api/v1/workspace/search": "an agent connected to some projects must name one of them (project_id)",
}

// Every workspace list a project key, a key limited to some services or an
// agent connected to some projects reaches keeps to their projects and
// services, and an agent connected to every project sees all of it. A new
// such route (keyLists, agentWorkspaceReads) fails here until it has a case.
func TestScopedCallersWorkspaceListsStayInTheirProjects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	log := zap.NewNop()
	dir := &directory{users: map[string]member{}, keys: map[string]string{}}
	owner := dir.add("owner", false)
	allScopes := []string{apikey.ScopeDeploy, apikey.ScopeVariables, apikey.ScopeCodeRead, apikey.ScopeCodeWrite, apikey.ScopeChecks,
		apikey.ScopeIssuesRead, apikey.ScopeIssuesWrite, apikey.ScopeDocsRead, apikey.ScopeDocsWrite, apikey.ScopeLogs}
	callers := &listCallers{directory: dir,
		keys: map[string]middleware.APIKeyIdentity{
			"paas_key":         {ID: "k1", UserID: owner, ProjectID: listProjectB, OrgID: testOrg, Scopes: allScopes},
			"paas_service_key": {ID: "k2", UserID: owner, ProjectID: listProjectB, OrgID: testOrg, Scopes: allScopes, ServiceIDs: []string{listServiceB1}},
		},
		agents: map[string]middleware.AgentIdentity{
			"toft_oat_agent":     {ConnectionID: "c1", UserID: owner, OrgID: testOrg, ProjectIDs: []string{listProjectB}, Scopes: []string{apikey.AgentScopeRead}},
			"toft_oat_all_agent": {ConnectionID: "c2", UserID: owner, OrgID: testOrg, AllProjects: true, Scopes: []string{apikey.AgentScopeRead}},
			"toft_oat_no_agent":  {ConnectionID: "c3", UserID: owner, OrgID: testOrg, Scopes: []string{apikey.AgentScopeRead}},
		},
	}
	tokens := map[string]string{"key": "paas_key", "service key": "paas_service_key", "agent": "toft_oat_agent", "every-project agent": "toft_oat_all_agent",
		"no-project agent": "toft_oat_no_agent"}

	projects := project.NewService(twoProjects{})
	services := service.NewServiceManager(twoProjectsServices{}, log)
	h := testHandlers()
	h.project = project.NewHandler(projects, nil, log)
	h.service = service.NewHandler(services, projects, dir, nil, nil, log)
	servers := server.NewService(twoProjectsServers{}, "")
	servers.WithAllocReader(serverAllocations{})
	h.server = server.NewHandler(servers, nil, log)
	r := newRouter(&config.Config{JWTSecret: accessSecret}, log, h, routerDeps{apiKeys: callers, orgs: callers, users: callers, services: services})

	get := func(path, token string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, ginParam.ReplaceAllString(path, probeService), nil)
		req.RemoteAddr = dir.nextAddr()
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Body.Bytes()
	}

	for _, ri := range r.Routes() {
		if ri.Method != http.MethodGet || strings.Contains(ri.Path, ":serviceID") || strings.Contains(ri.Path, ":projectID") ||
			strings.Contains(ri.Path, ":environmentID") || selfAuthenticated["GET "+ginParam.ReplaceAllString(ri.Path, "{$1}")] {
			continue
		}
		route := ri.Method + " " + ri.Path
		anonymous, _ := get(ri.Path, "")
		key, _ := get(ri.Path, tokens["key"])
		_, agent := apikey.AgentScopeFor(ri.Method, ri.Path)
		keyReaches := anonymous == http.StatusUnauthorized && key != http.StatusUnauthorized && key != http.StatusForbidden
		if (keyReaches || agent) && workspaceLists[route] == nil && notProjectLists[route] == "" && route != capacityRoute {
			t.Errorf("%s reaches a scoped key or an agent and names no project: give it a case in workspaceLists, or say in notProjectLists why it needs none", route)
		}
	}

	for route, want := range workspaceLists {
		for who, ids := range want {
			status, body := get(strings.TrimPrefix(route, "GET "), tokens[who])
			var out struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if status != http.StatusOK || json.Unmarshal(body, &out) != nil {
				t.Errorf("%s as the %s: %d %s", route, who, status, body)
				continue
			}
			got := make([]string, 0, len(out.Data))
			for _, row := range out.Data {
				got = append(got, row.ID)
			}
			slices.Sort(got)
			if !slices.Equal(got, ids) {
				t.Errorf("%s as the %s returns %v, want %v", route, who, got, ids)
			}
		}
	}

	// An agent connected to B: a server B runs nothing on is refused as one
	// outside the workspace is, and B's server comes without the other
	// workspaces' part; the every-project agent sees that part.
	capacity := func(serverID, who string) (int, string) {
		status, body := get("/api/v1/servers/"+serverID+"/capacity-summary", tokens[who])
		return status, string(body)
	}
	foreignStatus, foreign := capacity(listServerF, "agent")
	if foreignStatus != http.StatusNotFound {
		t.Fatalf("another workspace's server: %d %s", foreignStatus, foreign)
	}
	for _, id := range []string{listServerA, listServerS} {
		if status, body := capacity(id, "agent"); status != foreignStatus || body != foreign {
			t.Errorf("%s as the agent on %s: %d %s, want %d %s", capacityRoute, id, status, body, foreignStatus, foreign)
		}
	}
	if status, body := capacity(listServerB, "agent"); status != http.StatusOK || strings.Contains(body, "workspaces") {
		t.Errorf("%s as the agent on its server: %d %s, want 200 without workspaces", capacityRoute, status, body)
	}
	if status, body := capacity(listServerA, "no-project agent"); status != foreignStatus || body != foreign {
		t.Errorf("%s as the no-project agent: %d %s", capacityRoute, status, body)
	}
	if status, body := capacity(listServerA, "every-project agent"); status != http.StatusOK || !strings.Contains(body, "secret-project") {
		t.Errorf("%s as the every-project agent: %d %s, want 200 with workspaces", capacityRoute, status, body)
	}
}
