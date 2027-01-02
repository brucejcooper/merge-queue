package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What the pull request is told of an override is so: that the forge refused it, or that its answer was lost.
func TestOverrideThatFailedIsSaid(t *testing.T) {
	for answer, last := range map[int]string{http.StatusCreated: "it is down", http.StatusForbidden: "No override", http.StatusGatewayTimeout: "isn't known", 0: "isn't known"} {
		var said []string
		forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/comments"):
				var c struct{ Body string }
				_ = json.NewDecoder(r.Body).Decode(&c)
				said = append(said, c.Body)
				w.WriteHeader(http.StatusCreated)
			case strings.Contains(r.URL.Path, "/statuses/") && answer == 0: // cut off
				panic(http.ErrAbortHandler)
			case strings.Contains(r.URL.Path, "/statuses/"):
				w.WriteHeader(answer)
			}
			_, _ = w.Write([]byte(`{"number":7,"head":{"sha":"abc"}}`))
		}))
		t.Setenv("MERGE_QUEUE_TOKEN", "t")
		code := override([]string{"-forge", forge.URL, "-repo", "o/r", "-pr", "7", "-reason", "it is down"})
		forge.Close()
		if (code == 0) != (answer == http.StatusCreated) || !strings.Contains(said[0], "it is down") || !strings.Contains(said[len(said)-1], last) {
			t.Errorf("answered %d: exit %d, said %q", answer, code, said)
		}
	}
}
