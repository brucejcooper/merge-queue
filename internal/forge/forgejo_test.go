package forge

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
	if got := Excerpt(failed+post, 60); len(got) > longest+200 || !strings.Contains(got, " [cut] ") {
		t.Fatalf("a line not cut: %d bytes: %q", len(got), got)
	}
	// A step of the cleanup that fails is what says why.
	bad := failed + "⭐ Run Post actions/cache@v4\nno space left\n  ❌  Failure - Post actions/cache@v4\n"
	if got := Excerpt(bad, 60); !strings.Contains(got, "no space left") {
		t.Fatalf("%q", got)
	}
}

// A test that failed is named with what it said, and a panic with where it was: not only which
// (review of #8). The lines are of AAE's runs 8960 and 8919.
func TestExcerptSaysWhyNotOnlyWhich(t *testing.T) {
	at := func(lines ...string) string {
		for i, l := range lines {
			lines[i] = "2026-12-23T03:13:42.3205776Z " + l
		}
		return strings.Join(lines, "\n")
	}
	got := Excerpt(at("scheduler: recovering", "--- FAIL: TestLook (30.03s)",
		"    allowance_hold_test.go:414: timed out after 30s waiting for the VM being made",
		"scheduler: closed", "    not the test's", "FAIL"), 60)
	want := at("--- FAIL: TestLook (30.03s)",
		"    allowance_hold_test.go:414: timed out after 30s waiting for the VM being made", "FAIL")
	if got != want {
		t.Fatalf("%q; want %q", got, want)
	}
	trace := []string{"--- FAIL: TestNews (0.00s)", "panic: runtime error: invalid memory address", "[signal SIGSEGV]", "",
		"goroutine 8 [running]:", "testing.tRunner.func1.2()", "\ttesting.go:2125", "testing.tRunner.func1()", "\ttesting.go:2128",
		"panic()", "\tpanic.go:860", "aae/internal/scheduler.(*task).said()", "\tnews.go:12", "more", "and more"}
	if got := Excerpt(at(trace...), 60); !strings.Contains(got, "news.go:12") || strings.Contains(got, "and more") {
		t.Fatalf("%q", got)
	}
	// More than fit: the first, with its message, and the last.
	var many []string
	for i := range 30 {
		many = append(many, fmt.Sprintf("--- FAIL: Test%d (0.00s)", i), fmt.Sprintf("    x_test.go:%d: broke", i))
	}
	got = Excerpt(at(append(many, "FLAKY the last")...), 10)
	if l := strings.Split(got, "\n"); len(l) != 11 || !strings.Contains(l[1], "x_test.go:0: broke") || l[5] != "[…]" || !strings.Contains(l[10], "FLAKY the last") {
		t.Fatalf("%q", got)
	}
	// A failure far along a long line is still found, and still there once it is cut.
	if got := Excerpt("start\n"+strings.Repeat("x", 600)+" panic: boom", 60); !strings.HasSuffix(got, "panic: boom") || strings.Contains(got, "start") {
		t.Fatalf("%q", got)
	}
}

// A test that logs before it fails keeps why it failed, and a package that doesn't compile the
// compiler's word (review of #9): two changes that clash once merged fail like this.
func TestExcerptKeepsTheReasonLastAndTheCompilers(t *testing.T) {
	log := "--- FAIL: TestX (0.00s)\n"
	for i := range 8 {
		log += fmt.Sprintf("    x_test.go:9: step %d\n", i)
	}
	log += "    x_test.go:12: THE REASON\nok  \tt/other"
	want := "--- FAIL: TestX (0.00s)\n    x_test.go:9: step 0\n    x_test.go:9: step 1\n    x_test.go:9: step 2\n[…]\n" +
		"    x_test.go:9: step 6\n    x_test.go:9: step 7\n    x_test.go:12: THE REASON"
	if got := Excerpt(log, 60); got != want {
		t.Fatalf("%q; want %q", got, want)
	}
	// As go 1.27 printed it, its stamps as a runner writes them.
	at := "2026-12-23T03:13:42.3205776Z "
	build := at + "# t/b [t/b.test]\n" + at + "b/b.go:3:12: cannot use x as string value\n" + at + "\thave int\n" + at + "FAIL\tt/b [build failed]\n" + at + "done"
	want = at + "b/b.go:3:12: cannot use x as string value\n" + at + "\thave int\n" + at + "FAIL\tt/b [build failed]"
	if got := Excerpt(build, 60); got != want {
		t.Fatalf("%q; want %q", got, want)
	}
}

// The timeline vouches for its newest commit where it was never closed before the last push, nor pointed at another branch; and for
// those who approved it before it was closed, and didn't take that back.
func TestShownIsWhatTheTimelineVouchesFor(t *testing.T) {
	at := func(hour int, what, body string) string {
		return fmt.Sprintf(`{"type":%q,"body":%q,"created_at":"2026-12-20T%02d:00:00+08:00"}`, what, body, hour+8)
	}
	push := func(hour int, commits ...string) string {
		return at(hour, "pull_push", `{"is_force_push":false,"commit_ids":["`+strings.Join(commits, `","`)+`"]}`)
	}
	forced := func(hour int, was, is string) string {
		return at(hour, "pull_push", fmt.Sprintf(`{"is_force_push":true,"commit_ids":[%q,%q]}`, was, is))
	}
	shut := at(3, "close", "") + "," + at(3, "reopen", "")
	sent := func(id int64) string {
		return fmt.Sprintf(`{"type":"review","review_id":%d,"created_at":"2026-12-20T12:00:00+08:00"}`, id)
	}
	asked := func(who string, withdrawn bool) string {
		return fmt.Sprintf(`{"type":"review_request","review_id":7,"assignee":{"login":%q},"removed_assignee":%v,"created_at":"2026-12-20T12:00:00+08:00"}`, who, withdrawn)
	}
	dismissed := func(id int64) string { return strings.Replace(sent(id), "review", "dismiss_review", 1) }
	rs := []Review{ // 9 is a comment, which isn't among them
		{ID: 1, User: "Ann", Approves: true, Commit: "h", Gone: true}, {ID: 2, User: "ann", Commit: "h", Gone: true}, {ID: 3, User: "ann", Approves: true, Commit: "h"},
		{ID: 4, User: "ann", Approves: true, Commit: "a", Gone: true}, {ID: 5, User: "bob", Commit: "h", Gone: true}, {ID: 6, User: "bob", Approves: true, Commit: "h"},
	}
	for name, c := range map[string]struct {
		timeline []string
		from     int // 0: not told
		gap      bool
		saw      string
	}{
		"opened with it":                      {[]string{push(1, "a", "h"), sent(6)}, 1, false, "bob"},
		"pushed later":                        {[]string{push(1, "a"), sent(4), push(2, "b", "h"), sent(6)}, 2, false, "bob"},
		"a push on top":                       {[]string{push(1, "h", "a"), sent(3)}, 0, false, ""},
		"named only as it was replaced":       {[]string{push(1, "a"), forced(2, "h", "twin"), sent(3), forced(3, "twin", "h"), sent(6)}, 3, false, "bob"},
		"replaced":                            {[]string{push(1, "h"), sent(3), push(2, "h", "twin")}, 0, false, ""},
		"replaced and brought back":           {[]string{push(1, "h"), sent(1), push(2, "h", "twin"), dismissed(1), push(3, "twin", "h"), sent(3)}, 1, false, "ann"},
		"brought back, not approved again":    {[]string{push(1, "h"), sent(1), push(2, "h", "twin"), dismissed(1), push(3, "twin", "h")}, 1, false, ""},
		"closed and opened again":             {[]string{push(1, "h"), sent(1), shut, shut, sent(3), sent(6)}, 1, true, "ann"},
		"approved, taken back, and again":     {[]string{push(1, "h"), sent(1), sent(2), shut, sent(3)}, 1, true, ""},
		"taken back after the closing":        {[]string{push(1, "h"), sent(1), shut, sent(2), sent(3)}, 1, true, ""},
		"changes asked for first":             {[]string{push(1, "h"), sent(5), sent(6), shut}, 1, true, "bob"},
		"another's request takes none back":   {[]string{push(1, "h"), sent(1), sent(5), shut, sent(3)}, 1, true, "ann"},
		"dismissed by hand, and again":        {[]string{push(1, "h"), sent(1), dismissed(1), shut, sent(3)}, 1, true, ""},
		"asked for again, and given":          {[]string{push(1, "h"), sent(1), asked("Ann", false), shut, sent(3)}, 1, true, ""},
		"asked for again, given in time":      {[]string{push(1, "h"), sent(1), asked("Ann", false), sent(3), shut}, 1, true, "ann"},
		"asked for again, and withdrawn":      {[]string{push(1, "h"), sent(1), asked("Ann", false), asked("Ann", true), shut, sent(3)}, 1, true, "ann"},
		"another is asked":                    {[]string{push(1, "h"), sent(1), asked("bob", false), shut, sent(3)}, 1, true, "ann"},
		"asked for at first":                  {[]string{push(1, "h"), asked("Ann", false), sent(1), shut, sent(3)}, 1, true, "ann"},
		"a comment takes none back":           {[]string{push(1, "h"), sent(1), sent(9), shut, sent(3)}, 1, true, "ann"},
		"begun as a draft, sent after":        {[]string{push(1, "h"), sent(3), shut, sent(3)}, 1, true, ""},
		"begun as a draft, sent before":       {[]string{push(1, "h"), sent(3), sent(3), shut}, 1, true, "ann"},
		"of the commit before":                {[]string{push(1, "a"), push(2, "h"), sent(4), shut}, 2, true, ""},
		"came while closed":                   {[]string{push(1, "a"), shut, sent(3)}, 0, true, ""},
		"pushed after a closing":              {[]string{push(1, "a"), shut, push(4, "h"), sent(3)}, 0, true, ""},
		"closed, replaced and brought back":   {[]string{push(1, "h"), sent(1), shut, push(3, "h", "twin"), push(4, "twin", "h")}, 0, true, ""},
		"pointed at another branch":           {[]string{push(1, "h"), sent(3), at(2, "change_target_branch", "")}, 0, true, ""},
		"pushed after it was":                 {[]string{push(1, "a"), at(2, "change_target_branch", ""), push(3, "h"), sent(3)}, 0, true, ""},
		"in a comment's words":                {[]string{push(1, "a"), at(2, "comment", `{"commit_ids":["h"]}`)}, 0, false, ""},
		"a push of which nothing can be read": {[]string{push(1, "h"), at(2, "pull_push", "")}, 0, false, ""},
	} {
		f := &Forgejo{Token: "tk", URL: server(t, map[string]string{"/api/v1/repos/o/r/issues/7/timeline": "[" + strings.Join(c.timeline, ",") + "]"}).URL}
		s, err := f.Shown(context.Background(), "o/r", 7, "h", rs)
		hour := 0
		if !s.From.IsZero() {
			hour = s.From.UTC().Hour()
		}
		if saw := strings.Join(slices.Sorted(maps.Keys(s.Saw)), " "); err != nil || hour != c.from || s.Gap != c.gap || saw != c.saw {
			t.Errorf("%s: %+v %v", name, s, err)
		}
		if _, err := f.Shown(context.Background(), "o/r", 8, "h", rs); err == nil {
			t.Error("a timeline that can't be read")
		}
	}
}

// The commit of somebody's last word, where that is a yes they haven't taken back: what a push does to it on the forge is no word of theirs.
func TestYesIsTheirLastWord(t *testing.T) {
	at := func(hour int, what, more string) string {
		return fmt.Sprintf(`{"type":%q,"created_at":"2026-12-20T%02d:00:00Z"%s}`, what, hour, more)
	}
	push := func(hour int, forced bool, commits ...string) string {
		return at(hour, "pull_push", fmt.Sprintf(`,"body":%q`, fmt.Sprintf(`{"is_force_push":%v,"commit_ids":["%s"]}`, forced, strings.Join(commits, `","`))))
	}
	sent := func(id int) string { return at(5, "review", fmt.Sprintf(`,"review_id":%d`, id)) }
	dismissed := func(id int, by string) string {
		return at(6, "dismiss_review", fmt.Sprintf(`,"review_id":%d,"user":{"login":%q}`, id, by))
	}
	rs := []Review{{ID: 1, User: "Ann", Approves: true, Commit: "a", Gone: true}, {ID: 2, User: "ann", Commit: "a"}, {ID: 3, User: "ann", Approves: true, Commit: "b"}, {ID: 4, User: "bob", Approves: true, Commit: "b"}}
	for name, c := range map[string]struct {
		timeline []string
		commit   string
		from     int
	}{
		"dismissed by a push":                  {[]string{push(1, false, "x", "a"), sent(1), push(2, false, "b"), dismissed(1, "dev"), sent(4)}, "a", 1},
		"another later":                        {[]string{push(1, false, "a"), sent(1), push(2, false, "b"), dismissed(1, "dev"), sent(3)}, "b", 2},
		"a comment later":                      {[]string{push(1, false, "a"), sent(1), sent(9)}, "a", 1},
		"asked again":                          {[]string{push(1, false, "a"), sent(1), at(6, "review_request", `,"assignee":{"login":"ann"}`)}, "a", 1},
		"taken back":                           {[]string{push(1, false, "a"), sent(1), dismissed(1, "ann")}, "", 0},
		"taken back, by whom isn't said":       {[]string{push(1, false, "a"), sent(1), dismissed(1, "")}, "", 0},
		"changes asked for since":              {[]string{push(1, false, "a"), sent(1), sent(2)}, "", 0},
		"changes asked for before":             {[]string{push(1, false, "a"), sent(2), sent(1)}, "a", 1},
		"only somebody else's":                 {[]string{push(1, false, "b"), sent(4)}, "", 0},
		"replaced by force":                    {[]string{push(1, false, "a"), sent(1), push(2, true, "a", "b"), dismissed(1, "dev")}, "a", 1},
		"named only as it was replaced":        {[]string{push(1, false, "x"), sent(1), push(2, true, "a", "b")}, "", 0},
		"and brought back, no yes given since": {[]string{push(1, false, "x"), sent(1), push(2, true, "a", "b"), push(3, true, "b", "a")}, "", 0},
		"closed and opened again":              {[]string{push(1, false, "a"), sent(1), at(6, "close", ""), at(6, "reopen", "")}, "", 0},
		"pointed at another branch":            {[]string{push(1, false, "a"), at(2, "change_target_branch", ""), sent(1)}, "", 0},
	} {
		f := &Forgejo{Token: "tk", URL: server(t, map[string]string{"/api/v1/repos/o/r/issues/7/timeline": "[" + strings.Join(c.timeline, ",") + "]"}).URL}
		commit, from, err := f.Yes(context.Background(), "o/r", 7, "ann", rs)
		hour := 0
		if !from.IsZero() {
			hour = from.UTC().Hour()
		}
		if err != nil || commit != c.commit || hour != c.from {
			t.Errorf("%s: %q from %d, %v", name, commit, hour, err)
		}
	}
}
