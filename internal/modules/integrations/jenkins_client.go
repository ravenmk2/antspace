package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/ravenmk2/antspace/internal/diagnostic"
)

func validJenkinsName(name string) bool {
	if strings.ContainsAny(name, "\\\x00") || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
func jenkinsJobPath(name string) string {
	if name == "" {
		return ""
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return "/job/" + strings.Join(parts, "/job/")
}
func (j *JenkinsCall) Execute(ctx context.Context) (any, error) {
	if j.api == "jenkins.conn.list" {
		return j.local, nil
	}
	defer j.client.CloseIdleConnections()
	switch j.api {
	case "jenkins.job.list":
		return j.jobs(ctx)
	case "jenkins.job.get":
		return j.job(ctx)
	case "jenkins.job.build":
		return j.build(ctx)
	case "jenkins.queue.get":
		return j.queue(ctx)
	case "jenkins.build.get":
		return j.run(ctx)
	default:
		return nil, jenkinsInvalid("api")
	}
}

func (j *JenkinsCall) get(ctx context.Context, path, tree, missing string, out any) error {
	endpoint := j.base + path + "/api/json?" + url.Values{"tree": {tree}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return jenkinsPreparationFailure(err)
	}
	req.SetBasicAuth(j.username, j.token)
	req.Header.Set("Accept", "application/json")
	if ctx.Err() != nil {
		return &JenkinsFailure{Code: "JENKINS_CANCELLED", BeforeSend: true}
	}
	res, err := j.client.Do(req)
	if err != nil {
		return &JenkinsFailure{Code: "JENKINS_UNAVAILABLE", Network: diagnostic.NetworkClass(err)}
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return jenkinsStatus(res.StatusCode, missing)
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, out) != nil {
		return jenkinsFailure("JENKINS_INVALID_RESPONSE")
	}
	return nil
}
func jenkinsStatus(status int, missing string) error {
	code := "JENKINS_UNAVAILABLE"
	switch status {
	case 401, 403:
		code = "JENKINS_ACCESS_DENIED"
	case 404:
		code = missing
	case 400, 409:
		code = "JENKINS_REQUEST_REJECTED"
	}
	return &JenkinsFailure{Code: code, HTTPStatus: status}
}

type jenkinsItem struct {
	Class     string `json:"_class"`
	Name      string `json:"fullName"`
	Display   string `json:"displayName"`
	Buildable *bool  `json:"buildable"`
}

func (i jenkinsItem) kind() string {
	switch {
	case strings.HasSuffix(i.Class, "MultiBranchProject"):
		return "multibranch"
	case strings.HasSuffix(i.Class, ".Folder"), strings.HasSuffix(i.Class, ".OrganizationFolder"):
		return "folder"
	case i.Buildable != nil:
		return "job"
	default:
		return "unknown"
	}
}

func (j *JenkinsCall) jobs(ctx context.Context) (any, error) {
	offset := (j.args.Page - 1) * j.args.Size
	tree := fmt.Sprintf("jobs[fullName,displayName,buildable]{%d,%d}", offset, offset+j.args.Size+1)
	var response struct {
		Jobs *[]jenkinsItem `json:"jobs"`
	}
	if err := j.get(ctx, jenkinsJobPath(j.args.Folder), tree, "JOB_NOT_FOUND", &response); err != nil {
		return nil, err
	}
	if response.Jobs == nil {
		return nil, jenkinsFailure("JENKINS_NOT_A_FOLDER")
	}
	rows := *response.Jobs
	more := len(rows) > j.args.Size
	items := make([]map[string]string, 0, min(j.args.Size, len(rows)))
	for _, item := range rows[:min(j.args.Size, len(rows))] {
		if !validJenkinsName(item.Name) {
			return nil, jenkinsFailure("JENKINS_INVALID_RESPONSE")
		}
		items = append(items, map[string]string{"full_name": item.Name, "display_name": item.Display, "kind": item.kind()})
	}
	return jenkinsPage(items, j.args, more), nil
}

type jenkinsParameter struct {
	Class   string   `json:"_class"`
	Name    string   `json:"name"`
	Choices []string `json:"choices"`
	Default struct {
		Value any `json:"value"`
	} `json:"defaultParameterValue"`
}

func (p jenkinsParameter) public() map[string]any {
	out := map[string]any{"name": p.Name, "type": "unsupported"}
	switch p.Class {
	case "hudson.model.ChoiceParameterDefinition":
		out["type"], out["choices"] = "choice", p.Choices
	case "hudson.model.StringParameterDefinition", "hudson.model.TextParameterDefinition":
		out["type"] = "string"
	case "hudson.model.BooleanParameterDefinition":
		out["type"] = "boolean"
		if v, ok := p.Default.Value.(bool); ok {
			out["default"] = v
		}
		return out
	default:
		return out
	}
	if v, ok := p.Default.Value.(string); ok {
		out["default"] = v
	}
	return out
}

func (j *JenkinsCall) job(ctx context.Context) (any, error) {
	var response struct {
		jenkinsItem
		Last *struct {
			Number int `json:"number"`
		} `json:"lastBuild"`
		Properties []struct {
			Definitions []jenkinsParameter `json:"parameterDefinitions"`
		} `json:"property"`
	}
	tree := "fullName,displayName,buildable,lastBuild[number],property[parameterDefinitions[name,choices,defaultParameterValue[value]]]"
	if err := j.get(ctx, jenkinsJobPath(j.args.Job), tree, "JOB_NOT_FOUND", &response); err != nil {
		return nil, err
	}
	if response.kind() != "job" {
		return nil, jenkinsFailure("JENKINS_NOT_A_JOB")
	}
	if response.Name != j.args.Job {
		return nil, jenkinsFailure("JENKINS_INVALID_RESPONSE")
	}
	params := []map[string]any{}
	for _, prop := range response.Properties {
		for _, p := range prop.Definitions {
			params = append(params, p.public())
		}
	}
	var last *int
	if response.Last != nil {
		last = &response.Last.Number
	}
	return map[string]any{"full_name": response.Name, "display_name": response.Display, "buildable": *response.Buildable, "parameters": params, "last_build_number": last}, nil
}

func (j *JenkinsCall) build(ctx context.Context) (any, error) {
	endpoint := j.base + jenkinsJobPath(j.args.Job)
	var body io.Reader
	if j.args.Params == nil {
		endpoint += "/build"
	} else {
		endpoint += "/buildWithParameters"
		form := url.Values{}
		for name, value := range j.args.Params {
			form.Set(name, value)
		}
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, jenkinsPreparationFailure(err)
	}
	req.SetBasicAuth(j.username, j.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if ctx.Err() != nil {
		return nil, &JenkinsFailure{Code: "JENKINS_CANCELLED", BeforeSend: true}
	}
	unknown := &JenkinsFailure{Code: "JENKINS_BUILD_RESULT_UNKNOWN", Unknown: true}
	res, err := j.client.Do(req)
	if err != nil {
		unknown.Network = diagnostic.NetworkClass(err)
		return nil, unknown
	}
	defer func() { _ = res.Body.Close() }()
	unknown.HTTPStatus = res.StatusCode
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		return nil, jenkinsStatus(res.StatusCode, "JOB_NOT_FOUND")
	}
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusSeeOther {
		return nil, unknown
	}
	loc, err := res.Location()
	baseURL := req.URL
	if err != nil || !strings.EqualFold(loc.Host, baseURL.Host) || loc.Scheme != baseURL.Scheme {
		return nil, unknown
	}
	configured, _ := url.Parse(j.base)
	queue, ok := strings.CutPrefix(strings.TrimSuffix(loc.EscapedPath(), "/"), configured.EscapedPath()+"/queue/item/")
	n, err := strconv.ParseInt(queue, 10, 64)
	if !ok || err != nil || n <= 0 || strconv.FormatInt(n, 10) != queue {
		return nil, unknown
	}
	return map[string]string{"queue_id": queue}, nil
}

func (j *JenkinsCall) queue(ctx context.Context) (any, error) {
	var response struct {
		ID   int64 `json:"id"`
		Task struct {
			Name string `json:"fullName"`
			URL  string `json:"url"`
		} `json:"task"`
		Cancelled  bool    `json:"cancelled"`
		Why        *string `json:"why"`
		Executable *struct {
			Number int `json:"number"`
		} `json:"executable"`
	}
	if err := j.get(ctx, "/queue/item/"+j.args.QueueID, "id,task[fullName,url],cancelled,why,executable[number]", "QUEUE_ITEM_NOT_FOUND", &response); err != nil {
		return nil, err
	}
	if strconv.FormatInt(response.ID, 10) != j.args.QueueID {
		return nil, jenkinsFailure("JENKINS_INVALID_RESPONSE")
	}
	matches := response.Task.Name == j.args.Job
	if response.Task.Name == "" {
		actual, err := url.Parse(response.Task.URL)
		expected, _ := url.Parse(j.base + jenkinsJobPath(j.args.Job))
		matches = err == nil && strings.TrimSuffix(actual.EscapedPath(), "/") == expected.EscapedPath()
	}
	if !matches {
		return nil, jenkinsFailure("QUEUE_ITEM_NOT_FOUND")
	}
	status := "queued"
	var number *int
	reason := response.Why
	if response.Cancelled {
		status = "cancelled"
		reason = nil
	} else if response.Executable != nil {
		if response.Executable.Number <= 0 {
			return nil, jenkinsFailure("JENKINS_INVALID_RESPONSE")
		}
		status = "started"
		number = &response.Executable.Number
		reason = nil
	}
	return map[string]any{"status": status, "build_number": number, "reason": reason}, nil
}

func (j *JenkinsCall) run(ctx context.Context) (any, error) {
	target := "lastBuild"
	if j.args.BuildNumber > 0 {
		target = strconv.Itoa(j.args.BuildNumber)
	}
	path := jenkinsJobPath(j.args.Job) + "/"
	var res struct {
		Number   int     `json:"number"`
		Building *bool   `json:"building"`
		Result   *string `json:"result"`
		Duration *int64  `json:"duration"`
	}
	if err := j.get(ctx, path+target, "number,building,result,duration", "BUILD_NOT_FOUND", &res); err != nil {
		return nil, err
	}
	if res.Number <= 0 || res.Building == nil || (j.args.BuildNumber != 0 && j.args.BuildNumber != res.Number) {
		return nil, jenkinsFailure("JENKINS_INVALID_RESPONSE")
	}
	status := "completed"
	if *res.Building {
		status = "running"
		res.Result = nil
		res.Duration = nil
	} else if res.Result == nil || res.Duration == nil {
		return nil, jenkinsFailure("JENKINS_INVALID_RESPONSE")
	}
	return map[string]any{"job": j.args.Job, "build_number": res.Number, "status": status, "result": res.Result, "duration_ms": res.Duration, "url": j.base + path + strconv.Itoa(res.Number) + "/"}, nil
}
