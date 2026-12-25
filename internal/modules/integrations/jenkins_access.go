package integrations

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ravenmk2/antspace/internal/agentcore"
	c "github.com/ravenmk2/antspace/internal/modules/collaboration"
	"github.com/ravenmk2/antspace/internal/modules/credentials"
	"github.com/ravenmk2/antspace/internal/modules/identity"
	"github.com/ravenmk2/antspace/internal/papi"
	"github.com/ravenmk2/antspace/internal/platform/httpx"
	"github.com/ravenmk2/antspace/internal/platform/resourcecode"
)

type jenkinsStore interface {
	Repository
	ProjectIDForCode(string) (uint64, error)
	JenkinsProjectCode(uint64) (string, error)
}

type JenkinsArgs struct {
	ConnID      string            `json:"conn_id"`
	Conn        string            `json:"conn"`
	Path        string            `json:"path"`
	Job         string            `json:"job"`
	Folder      string            `json:"folder"`
	Page        int               `json:"page"`
	Size        int               `json:"page_size"`
	Params      map[string]string `json:"params"`
	QueueID     string            `json:"queue_id"`
	BuildNumber int               `json:"build_number"`
}

func DecodeJenkinsArgs(raw json.RawMessage) (JenkinsArgs, error) {
	var a JenkinsArgs
	// Input has already passed the operation schema, including integer bounds.
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return a, &papi.Failure{Code: papi.InvalidArguments}
	}
	normalized, err := json.Marshal(obj)
	if err != nil {
		return a, err
	}
	if json.Unmarshal(normalized, &a) != nil {
		return a, &papi.Failure{Code: papi.InvalidArguments}
	}
	if a.Page == 0 {
		a.Page = 1
	}
	if a.Size == 0 {
		a.Size = 20
	}
	if a.QueueID != "" {
		if _, err = c.ID(a.QueueID); err != nil {
			return a, jenkinsInvalid("queue_id")
		}
	}
	for field, value := range map[string]string{"job": a.Job, "folder": a.Folder} {
		if value != "" && !validJenkinsName(value) {
			return a, jenkinsInvalid(field)
		}
	}
	return a, nil
}
func jenkinsInvalid(field string) error {
	return &papi.Failure{Code: papi.InvalidArguments, Field: "/args/" + field, Constraint: "invalidValue"}
}
func jenkinsDenied() error { return &papi.Failure{Code: "RESOURCE_ACCESS_DENIED"} }

type jenkinsAccess struct {
	r       jenkinsStore
	account uint64
	allowed func(*ServiceConnection) (bool, error)
}

func agentJenkinsAccess(tx identity.Tx, auth agentcore.Authorization) (jenkinsAccess, error) {
	r, ok := tx.(jenkinsStore)
	if !ok {
		return jenkinsAccess{}, integrity()
	}
	users, err := tx.LockUsers([]uint64{uint64(auth.AccountID)})
	if err != nil {
		return jenkinsAccess{}, err
	}
	u := users[uint64(auth.AccountID)]
	if u == nil || u.DeletedAt != nil || u.AuthVersion != uint64(auth.AccountVersion) || u.Status != "active" {
		return jenkinsAccess{}, jenkinsDenied()
	}
	scope := CredentialOwnership{Type: auth.AgentScopeKind, Owner: uint64(auth.AgentScopeID)}
	switch scope.Type {
	case "team", "project":
		if err := agentCollaborationAccess(tx, u, auth, c.Kind(scope.Type), scope.Owner); err != nil {
			return jenkinsAccess{}, jenkinsDenied()
		}
	case "platform":
		if scope.Owner != 0 {
			return jenkinsAccess{}, jenkinsDenied()
		}
	default:
		return jenkinsAccess{}, jenkinsDenied()
	}
	return jenkinsAccess{r: r, account: u.ID, allowed: func(conn *ServiceConnection) (bool, error) {
		ok, err := ConnectionAllowed(r, conn, scope)
		if ok && err == nil && scope.Type == "platform" {
			return userConnectionAllowed(r, conn, u.ID)
		}
		return ok, err
	}}, nil
}

func jenkinsLocator(path string) (resourcecode.Locator, error) {
	l, err := resourcecode.Parse(path)
	if err != nil || (l.ScopeKind != "platform" && l.ScopeKind != "project") {
		return l, jenkinsInvalid("conn")
	}
	return l, nil
}
func (a jenkinsAccess) path(conn *ServiceConnection) (string, error) {
	if !conn.ValidOwnership() {
		return "", integrity()
	}
	if conn.ProjectID == nil {
		return "platform/" + conn.Code, nil
	}
	code, err := a.r.JenkinsProjectCode(*conn.ProjectID)
	if err != nil {
		return "", err
	}
	return "project:" + code + "/" + conn.Code, nil
}
func (a jenkinsAccess) resolve(id, path string) (*ServiceConnection, string, error) {
	var l resourcecode.Locator
	var err error
	if path != "" {
		l, err = jenkinsLocator(path)
		if err != nil {
			return nil, "", err
		}
	}
	var conn *ServiceConnection
	if id != "" {
		n, errID := c.ID(id)
		if errID != nil {
			return nil, "", jenkinsInvalid("conn_id")
		}
		conn, err = a.r.Connection(n)
	} else {
		if path == "" {
			return nil, "", jenkinsInvalid("conn")
		}
		var owner uint64
		if l.ScopeKind == "project" {
			owner, err = a.r.ProjectIDForCode(l.ScopeCode)
			if err != nil {
				return nil, "", err
			}
			if owner == 0 {
				return nil, "", jenkinsDenied()
			}
		}
		conn, err = a.r.ConnectionByCode(l.ScopeKind, owner, l.Code)
	}
	if err != nil {
		return nil, "", err
	}
	if conn == nil || conn.Type != "jenkins" {
		return nil, "", jenkinsDenied()
	}
	ok, err := a.allowed(conn)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", jenkinsDenied()
	}
	canonical, err := a.path(conn)
	if err != nil {
		return nil, "", err
	}
	if path != "" && canonical != l.String() {
		return nil, "", jenkinsInvalid("conn")
	}
	if !conn.Enabled {
		return nil, "", &papi.Failure{Code: "RESOURCE_DISABLED"}
	}
	return conn, canonical, nil
}

func AgentJenkinsSelector(tx identity.Tx, auth agentcore.Authorization, id, path string) (string, string, error) {
	a, err := agentJenkinsAccess(tx, auth)
	if err != nil {
		return "", "", err
	}
	conn, canonical, err := a.resolve(id, path)
	if err != nil {
		return "", "", err
	}
	return fmt.Sprint(conn.ID), canonical, nil
}

type jenkinsConnection struct {
	ID    uint64 `json:"conn_id,string"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	Ready bool   `json:"credential_ready"`
}

func (a jenkinsAccess) list(args JenkinsArgs) (any, error) {
	filter := ""
	if args.Path != "" {
		l, err := jenkinsLocator(args.Path)
		if err != nil {
			return nil, jenkinsInvalid("path")
		}
		filter = l.String()
	}
	conns, err := a.r.Connections()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(conns, func(x, y ServiceConnection) int {
		return cmp.Compare(x.ID, y.ID)
	})
	items := []jenkinsConnection{}
	skip := (args.Page - 1) * args.Size
	for _, conn := range conns {
		if !conn.Enabled || conn.Type != "jenkins" {
			continue
		}
		ok, err := a.allowed(&conn)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		path, err := a.path(&conn)
		if err != nil {
			return nil, err
		}
		if filter != "" && filter != path {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(items) == args.Size {
			return jenkinsPage(items, args, true), nil
		}
		cred, _, err := credentials.Selected(a.r, "service_connection", conn.ID, credentials.Scope{Type: "user", Owner: a.account}, "jenkins")
		if err != nil {
			return nil, err
		}
		items = append(items, jenkinsConnection{conn.ID, conn.Name, path, cred.Usable()})
	}
	return jenkinsPage(items, args, false), nil
}
func jenkinsPage(items any, a JenkinsArgs, more bool) any {
	var next *int
	if more {
		n := a.Page + 1
		next = &n
	}
	return map[string]any{"items": items, "page": a.Page, "page_size": a.Size, "next_page": next}
}

// JenkinsCall holds private transport material only for the lifetime of dispatch.
type JenkinsCall struct {
	ConnectionID          uint64
	Path                  string
	CredentialID          uint64
	MaterialVersion       uint64
	local                 any
	client                *http.Client
	base, username, token string
	api                   string
	args                  JenkinsArgs
}

func (s *Service) prepareJenkins(a jenkinsAccess, api string, args JenkinsArgs) (*JenkinsCall, error) {
	call := &JenkinsCall{api: api, args: args}
	if api == "jenkins.conn.list" {
		result, err := a.list(args)
		call.local = result
		return call, err
	}
	conn, path, err := a.resolve(args.ConnID, args.Conn)
	if err != nil {
		return call, err
	}
	call.ConnectionID, call.Path = conn.ID, path
	cred, _, err := credentials.Selected(a.r, "service_connection", conn.ID, credentials.Scope{Type: "user", Owner: a.account}, "jenkins")
	if err != nil {
		return call, err
	}
	if cred != nil {
		call.CredentialID = cred.ID
	}
	if !cred.Usable() {
		return call, &papi.Failure{Code: "CREDENTIAL_UNAVAILABLE"}
	}
	cfg, err := config(a.r, conn)
	if err != nil {
		return call, err
	}
	if s == nil || s.CredentialCipher == nil {
		return call, integrity()
	}
	material, err := credentials.Open(a.r, s.CredentialCipher, cred)
	if err != nil {
		return call, err
	}
	if strings.Contains(cred.Identifier, ":") || validateToken(material.Value) != nil {
		return call, &papi.Failure{Code: "CREDENTIAL_UNAVAILABLE"}
	}
	call.base = strings.TrimRight(cfg.BaseURL, "/")
	call.username, call.token = cred.Identifier, material.Value
	call.MaterialVersion = cred.MaterialVersion
	tr := s.JenkinsTransport
	if tr == nil {
		tr = transport(cfg)
	}
	call.client = &http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return call, nil
}
func (s *Service) PrepareJobJenkins(tx identity.Tx, project, account uint64, api string, args JenkinsArgs) (*JenkinsCall, error) {
	r, ok := tx.(jenkinsStore)
	if !ok {
		return nil, integrity()
	}
	a := jenkinsAccess{r: r, account: account, allowed: func(conn *ServiceConnection) (bool, error) { return JobConnectionAllowed(r, conn, project, account) }}
	return s.prepareJenkins(a, api, args)
}
func (s *Service) AgentJenkins(ctx context.Context, x agentcore.ExecutionContext, api string, raw json.RawMessage) (json.RawMessage, error) {
	args, err := DecodeJenkinsArgs(raw)
	if err != nil {
		return nil, err
	}
	store, err := s.Store()
	if err != nil {
		return nil, jenkinsPreparationFailure(err)
	}
	var call *JenkinsCall
	err = store.Transact(ctx, func(tx identity.Tx) error {
		a, err := agentJenkinsAccess(tx, x.Authorization)
		if err != nil {
			return err
		}
		call, err = s.prepareJenkins(a, api, args)
		return err
	})
	if err != nil {
		return nil, jenkinsPreparationFailure(err)
	}
	result, err := call.Execute(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// JenkinsFailure separates a failed lookup or a rejected request from a
// submitted build whose receipt was lost. Never retain the raw request error.
type JenkinsFailure struct {
	Code       string
	BeforeSend bool
	Unknown    bool
	HTTPStatus int
	Network    string
}

func (e *JenkinsFailure) Error() string { return e.Code }

func jenkinsFailure(code string) *JenkinsFailure { return &JenkinsFailure{Code: code} }

func jenkinsPreparationFailure(err error) error {
	var validation *papi.Failure
	if errors.As(err, &validation) {
		return err
	}
	code := "JENKINS_REQUEST_FAILED"
	var api *httpx.Error
	if errors.As(err, &api) {
		code = api.Code
	}
	return &JenkinsFailure{Code: code, BeforeSend: true}
}
