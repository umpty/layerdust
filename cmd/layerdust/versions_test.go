package main_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestReleaseWaitsForEveryVersion asks the check of a release about answers of GitHub.
func TestReleaseWaitsForEveryVersion(t *testing.T) {
	t.Parallel()

	const (
		change  = `{"pull_request": {"title": "Say more", "head": {"sha": "abc"}}}`
		release = `{"pull_request": {"title": "Release v1.2.3", "head": {"sha": "abc"}}}`
		push    = `{}`
		branch  = "branch"
		tag     = "tag"
		success = `[{"status": "completed", "conclusion": "success"}]`
	)

	for name, test := range map[string]struct {
		event, kind, runs, want string
		fails                   bool
	}{
		"a change":                   {change, branch, `[]`, "", false},
		"a push":                     {push, branch, `[]`, "", false},
		"a release":                  {release, branch, success, "passed for abc", false},
		"a release that fails":       {release, branch, `[{"status": "completed", "conclusion": "failure"}]`, "it is failure", true},
		"a release that is not done": {release, branch, `[{"status": "in_progress", "conclusion": null}]`, "it is in_progress", true},
		"a release without a run":    {release, branch, `[]`, "it is missing", true},
		"a tag":                      {push, tag, success, "passed for abc", false},
		"a tag that fails":           {push, tag, `[{"status": "completed", "conclusion": "cancelled"}]`, "it is cancelled", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				answer := ""

				switch request.URL.Path {
				case "/repos/umpty/layerdust/commits/merged/pulls":
					answer = `[{"head": {"sha": "abc"}}]`
				case "/repos/umpty/layerdust/actions/workflows/versions.yml/runs":
					if request.URL.Query().Get("head_sha") == "abc" {
						answer = `{"workflow_runs": ` + test.runs + `}`
					}
				}

				if _, err := fmt.Fprint(writer, answer); err != nil {
					t.Errorf("answer: %v", err)
				}
			}))
			defer server.Close()

			event := filepath.Join(t.TempDir(), "event.json")
			if err := os.WriteFile(event, []byte(test.event), 0o600); err != nil {
				t.Fatalf("write the event: %v", err)
			}

			command := exec.CommandContext(t.Context(), "../../scripts/versions", "1")
			command.Env = []string{
				"PATH=" + os.Getenv("PATH"), "RUNNER_OS=Linux", "GITHUB_API_URL=" + server.URL, "GITHUB_REPOSITORY=umpty/layerdust",
				"GITHUB_SHA=merged", "GITHUB_REF_TYPE=" + test.kind, "GITHUB_EVENT_PATH=" + event,
			}

			output, err := command.CombinedOutput()
			if (err != nil) != test.fails || !strings.Contains(string(output), test.want) {
				t.Errorf("err = %v, output = %q, want %q", err, output, test.want)
			}
		})
	}
}
