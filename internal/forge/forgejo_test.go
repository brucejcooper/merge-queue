package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Forgejo 15 lists a repository's whole history of runs when a request names no page, whatever its
// limit: the queue's own request goes to Forgejo's port, so it names the page itself.
func TestFailureLogNamesThePageOfItsRunList(t *testing.T) {
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		w.Write([]byte(`{"workflow_runs":[]}`))
	}))
	defer s.Close()
	(&Forgejo{URL: s.URL, HC: s.Client()}).FailureLog(context.Background(), "o/r", "abc")
	want := "/api/v1/repos/o/r/actions/runs?head_sha=abc&page=1&limit=20"
	if len(asked) != 1 || asked[0] != want {
		t.Fatalf("asked %q; want %q", asked, want)
	}
}

// server answers each path of replies, to the queue's token, and 404 to all else, as Forgejo does.
func server(t *testing.T, replies map[string]string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, ok := replies[r.URL.Path]
		if !ok || r.Header.Get("Authorization") != "token tk" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"The target couldn't be found."}`))
			return
		}
		w.Write([]byte(reply))
	}))
	t.Cleanup(s.Close)
	return s
}

// The replies the real forge and the log reader beside it gave for a failed check (run 8491 of
// AAE, 2026-12-23), cut to what is read and a little more. Forgejo 15 has the list of runs and
// neither of the other two calls.
const (
	runs = `{"workflow_runs":[{"id":8491,"commit_sha":"abc","status":"failure","event":"pull_request","trigger_event":"pull_request_target"}],"total_count":1}`
	jobs = `[{"id": 14345, "run_id": 8491, "attempt": 1, "repo_id": 28, "owner_id": 2, "name": "check", "needs": null, "runs_on": ["pr"], "task_id": 14093, "status": "failure"}]`
	log  = "2026-12-23T06:00:00.0000001Z == tests\n2026-12-23T06:00:01.0000001Z --- FAIL: TestIt (0.00s)\n2026-12-23T06:00:02.0000001Z done\n"

	runsPath = "/api/v1/repos/o/r/actions/runs"
	jobsPath = "/api/v1/repos/o/r/actions/runs/8491/jobs"
	logPath  = "/api/v1/repos/o/r/actions/jobs/14345/logs"
)

// The log is asked where the logs are (design.md D9), not of the forge that hasn't the calls.
func TestFailureLogAsksWhereTheLogsAre(t *testing.T) {
	forge := server(t, map[string]string{runsPath: runs})
	logs := server(t, map[string]string{jobsPath: jobs, logPath: log})
	got, err := (&Forgejo{URL: forge.URL, Logs: logs.URL, Token: "tk"}).FailureLog(context.Background(), "o/r", "abc")
	if want := "2026-12-23T06:00:01.0000001Z --- FAIL: TestIt (0.00s)"; err != nil || got != want {
		t.Fatalf("%q, %v; want %q", got, err, want)
	}
	// From Forgejo 16 the forge has them itself: nothing more to name.
	sixteen := server(t, map[string]string{runsPath: runs, jobsPath: jobs, logPath: log})
	if again, err := (&Forgejo{URL: sixteen.URL, Token: "tk"}).FailureLog(context.Background(), "o/r", "abc"); err != nil || again != got {
		t.Fatalf("%q, %v", again, err)
	}
}

// A log that can't be had is said, with why: never nothing and no error.
func TestFailureLogSaysWhyThereIsNone(t *testing.T) {
	for _, c := range []struct {
		name    string
		replies map[string]string
		why     string
	}{
		{"Forgejo 15, asked for the jobs", map[string]string{runsPath: runs}, "/actions/runs/8491/jobs: 404"},
		{"no log of the job", map[string]string{runsPath: runs, jobsPath: jobs}, "/actions/jobs/14345/logs: 404"},
		{"an empty log", map[string]string{runsPath: runs, jobsPath: jobs, logPath: "\n"}, "job 14345's log is empty"},
		{"no job of it failed", map[string]string{runsPath: runs, jobsPath: `[]`}, "no failed job"},
		{"no run of it failed", map[string]string{runsPath: `{"workflow_runs":[]}`}, "no failed job"},
		{"another shape of jobs", map[string]string{runsPath: runs, jobsPath: `{"jobs":[]}`}, "cannot unmarshal"},
		{"no list of runs", nil, "/actions/runs?head_sha=abc&page=1&limit=20: 404"},
	} {
		got, err := (&Forgejo{URL: server(t, c.replies).URL, Token: "tk"}).FailureLog(context.Background(), "o/r", "abc")
		if got != "" || err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %q, %v; want an error with %q", c.name, got, err, c.why)
		}
	}
}

// Where no line says FAIL, the end of the log is what the failed step said, not the runner's
// cleanup after it, and no line is without end.
func TestExcerptEndsAtTheStepThatFailed(t *testing.T) {
	git := "remote: Counting objects:" + strings.Repeat(" 1%\r", 1000)
	failed := git + "\nTestIt begins with no t.Parallel()\n⚙️ [runner]: RUN exit status 1\n"
	post := "⭐ Run Post actions/checkout@v4\ngit version 2.54.0\n  ✅  Success - Post actions/checkout@v4\n🏁  Job failed\n"
	got := Excerpt(failed+post, 2)
	if want := "TestIt begins with no t.Parallel()\n⚙️ [runner]: RUN exit status 1"; got != want {
		t.Fatalf("%q; want %q", got, want)
	}
	if got := Excerpt(failed+post, 60); len(got) > longest+200 || !strings.Contains(got, " [cut]\n") {
		t.Fatalf("a line not cut: %d bytes: %q", len(got), got)
	}
	// A step of the cleanup that fails is what says why.
	bad := failed + "⭐ Run Post actions/cache@v4\nno space left\n  ❌  Failure - Post actions/cache@v4\n"
	if got := Excerpt(bad, 60); !strings.Contains(got, "no space left") {
		t.Fatalf("%q", got)
	}
}
