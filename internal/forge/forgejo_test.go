package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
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
