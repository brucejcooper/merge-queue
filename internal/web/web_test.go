package web

import (
	"strings"
	"testing"
	"time"

	"git.8bitcloud.com/bruce/merge-queue/internal/queue"
)

// One whose check failed while one ahead hasn't passed isn't "being checked": the page says what it is.
func TestAHeldOneSaysSo(t *testing.T) {
	d, _ := doing(queue.Entry{Trial: "abc", Pushed: time.Now(), Held: "its check failed"}, time.Now())
	if !strings.HasPrefix(d, "its check failed, but one ahead hasn't passed yet") {
		t.Fatal(d)
	}
}
