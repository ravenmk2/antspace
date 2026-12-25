package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestJenkinsOperations(t *testing.T) {
	const job = "apps/feature%2Ftest"
	const path = "/ci/job/apps/job/feature%252Ftest"
	for _, tc := range []struct {
		name, api, target, response, location, want, errorCode string
		args                                                   JenkinsArgs
		status                                                 int
	}{
		{name: "folder page", api: "jenkins.job.list", target: "/ci/job/apps/api/json", args: JenkinsArgs{Folder: "apps", Page: 1, Size: 1}, response: `{"jobs":[{"_class":"org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject","fullName":"apps/repo","displayName":"repo"},{"fullName":"apps/b"}]}`, want: `{"items":[{"display_name":"repo","full_name":"apps/repo","kind":"multibranch"}],"next_page":2,"page":1,"page_size":1}`},
		{name: "parameter projection", api: "jenkins.job.get", target: path + "/api/json", args: JenkinsArgs{Job: job}, response: `{"fullName":"apps/feature%2Ftest","displayName":"feature/test","buildable":false,"property":[{"parameterDefinitions":[{"_class":"hudson.model.BooleanParameterDefinition","name":"FLAG","defaultParameterValue":{"value":false}},{"_class":"hudson.model.StringParameterDefinition","name":"TEXT","defaultParameterValue":{"value":""}},{"_class":"hudson.model.PasswordParameterDefinition","name":"SECRET","defaultParameterValue":{"value":"hidden"}}]}]}`, want: `{"buildable":false,"display_name":"feature/test","full_name":"apps/feature%2Ftest","last_build_number":null,"parameters":[{"default":false,"name":"FLAG","type":"boolean"},{"default":"","name":"TEXT","type":"string"},{"name":"SECRET","type":"unsupported"}]}`},
		{name: "plain build", api: "jenkins.job.build", target: path + "/build", args: JenkinsArgs{Job: job}, location: "/ci/queue/item/31/", status: 201, want: `{"queue_id":"31"}`},
		{name: "empty overrides", api: "jenkins.job.build", target: path + "/buildWithParameters", args: JenkinsArgs{Job: job, Params: map[string]string{}}, location: "/ci/queue/item/31/", status: 303, want: `{"queue_id":"31"}`},
		{name: "lost receipt", api: "jenkins.job.build", target: path + "/build", args: JenkinsArgs{Job: job}, location: "/elsewhere", status: 201, errorCode: "JENKINS_BUILD_RESULT_UNKNOWN"},
		{name: "queue waiting", api: "jenkins.queue.get", target: "/ci/queue/item/31/api/json", args: JenkinsArgs{Job: job, QueueID: "31"}, response: `{"id":31,"task":{"fullName":"apps/feature%2Ftest"},"why":"Waiting for executor"}`, want: `{"build_number":null,"reason":"Waiting for executor","status":"queued"}`},
		{name: "queue started", api: "jenkins.queue.get", target: "/ci/queue/item/31/api/json", args: JenkinsArgs{Job: job, QueueID: "31"}, response: `{"id":31,"task":{"fullName":"apps/feature%2Ftest"},"executable":{"number":5}}`, want: `{"build_number":5,"reason":null,"status":"started"}`},
		{name: "queue cancelled", api: "jenkins.queue.get", target: "/ci/queue/item/31/api/json", args: JenkinsArgs{Job: job, QueueID: "31"}, response: `{"id":31,"task":{"fullName":"apps/feature%2Ftest"},"cancelled":true}`, want: `{"build_number":null,"reason":null,"status":"cancelled"}`},
		{name: "queue job mismatch", api: "jenkins.queue.get", target: "/ci/queue/item/31/api/json", args: JenkinsArgs{Job: job, QueueID: "31"}, response: `{"id":31,"task":{"fullName":"unrelated"}}`, errorCode: "QUEUE_ITEM_NOT_FOUND"},
		{name: "expired queue", api: "jenkins.queue.get", target: "/ci/queue/item/31/api/json", args: JenkinsArgs{Job: job, QueueID: "31"}, status: 404, errorCode: "QUEUE_ITEM_NOT_FOUND"},
		{name: "access denied", api: "jenkins.job.get", target: path + "/api/json", args: JenkinsArgs{Job: job}, status: 403, errorCode: "JENKINS_ACCESS_DENIED"},
		{name: "read gateway failure", api: "jenkins.build.get", target: path + "/lastBuild/api/json", args: JenkinsArgs{Job: job}, status: 502, errorCode: "JENKINS_UNAVAILABLE"},
		{name: "invalid response", api: "jenkins.job.get", target: path + "/api/json", args: JenkinsArgs{Job: job}, response: "not json", errorCode: "JENKINS_INVALID_RESPONSE"},
		{name: "rejected build", api: "jenkins.job.build", target: path + "/build", args: JenkinsArgs{Job: job}, status: 403, errorCode: "JENKINS_ACCESS_DENIED"},
		{name: "build gateway failure", api: "jenkins.job.build", target: path + "/build", args: JenkinsArgs{Job: job}, status: 502, errorCode: "JENKINS_BUILD_RESULT_UNKNOWN"},
		{name: "latest running", api: "jenkins.build.get", target: path + "/lastBuild/api/json", args: JenkinsArgs{Job: job}, response: `{"number":5,"building":true,"result":"FAILURE","duration":0}`, want: `{"build_number":5,"duration_ms":null,"job":"apps/feature%2Ftest","result":null,"status":"running","url":"BASE/job/apps/job/feature%252Ftest/5/"}`},
		{name: "completed", api: "jenkins.build.get", target: path + "/5/api/json", args: JenkinsArgs{Job: job, BuildNumber: 5}, response: `{"number":5,"building":false,"result":"FAILURE","duration":300}`, want: `{"build_number":5,"duration_ms":300,"job":"apps/feature%2Ftest","result":"FAILURE","status":"completed","url":"BASE/job/apps/job/feature%252Ftest/5/"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.EscapedPath() != tc.target {
					t.Errorf("path: %s", r.URL.EscapedPath())
				}
				user, token, ok := r.BasicAuth()
				if !ok || user != "bot" || token != "test-api-token" {
					t.Error("missing authentication")
				}
				if tc.api == "jenkins.job.build" && r.Method != http.MethodPost {
					t.Error("expected POST")
				}
				if tc.location != "" {
					w.Header().Set("Location", tc.location)
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.response))
			}))
			defer server.Close()
			client := &http.Client{Transport: server.Client().Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			call := JenkinsCall{base: server.URL + "/ci", username: "bot", token: "test-api-token", client: client, api: tc.api, args: tc.args}
			value, err := call.Execute(t.Context())
			if calls.Load() != 1 {
				t.Fatalf("got %d remote calls", calls.Load())
			}
			if tc.errorCode != "" {
				var failure *JenkinsFailure
				if !errors.As(err, &failure) || failure.Code != tc.errorCode || failure.Unknown != (tc.errorCode == "JENKINS_BUILD_RESULT_UNKNOWN") || failure.BeforeSend {
					t.Fatal(err)
				}
				if tc.status >= 400 && failure.HTTPStatus != tc.status {
					t.Fatal("missing response status", failure.HTTPStatus)
				}
				return
			}
			body, _ := json.Marshal(value)
			if err != nil || string(body) != strings.ReplaceAll(tc.want, "BASE", call.base) {
				t.Fatalf("%s, %v", body, err)
			}
		})
	}
}

type jenkinsTimeoutTransport struct{ requests int }

func (tr *jenkinsTimeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	tr.requests++
	return nil, context.DeadlineExceeded
}

func TestJenkinsTimeoutAndCancellation(t *testing.T) {
	for _, api := range []string{"jenkins.job.get", "jenkins.job.build"} {
		t.Run(api, func(t *testing.T) {
			transport := &jenkinsTimeoutTransport{}
			call := JenkinsCall{api: api, base: "https://ci.invalid", client: &http.Client{Transport: transport}, args: JenkinsArgs{Job: "test"}}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err := call.Execute(ctx)
			var failure *JenkinsFailure
			if !errors.As(err, &failure) || !failure.BeforeSend || failure.Unknown || transport.requests != 0 {
				t.Fatal("cancelled request reached the transport", err)
			}
			_, err = call.Execute(t.Context())
			if !errors.As(err, &failure) || failure.Network != "timeout" || failure.BeforeSend ||
				failure.Unknown != (api == "jenkins.job.build") || transport.requests != 1 {
				t.Fatal("incorrect timeout outcome or replay", err, transport.requests)
			}
		})
	}
}
