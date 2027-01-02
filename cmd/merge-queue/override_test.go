package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What the pull request is told of an override is so: where the forge refuses the status, that too is written there.
func TestOverrideRefusedIsSaid(t *testing.T) {
	for _, refused := range []bool{false, true} {
		var said []string
		forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/comments"):
				var c struct{ Body string }
				_ = json.NewDecoder(r.Body).Decode(&c)
				said = append(said, c.Body)
				w.WriteHeader(http.StatusCreated)
			case strings.Contains(r.URL.Path, "/statuses/") && refused:
				w.WriteHeader(http.StatusForbidden)
			case strings.Contains(r.URL.Path, "/statuses/"):
				w.WriteHeader(http.StatusCreated)
			}
			_, _ = w.Write([]byte(`{"number":7,"head":{"sha":"abc"}}`))
		}))
		t.Setenv("MERGE_QUEUE_TOKEN", "t")
		code := override([]string{"-forge", forge.URL, "-repo", "o/r", "-pr", "7", "-reason", "it is down"})
		forge.Close()
		if (code != 0) != refused || len(said) == 0 || !strings.Contains(said[0], "it is down") ||
			refused != (len(said) == 2 && strings.Contains(said[1], "No override")) {
			t.Errorf("refused %v: exit %d, said %q", refused, code, said)
		}
	}
}
