package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAKeyItDoesntKnowIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	for queue, ok := range map[string]bool{
		`{"repo": "o/r", "approval_if_changed": [{"by": "ann", "paths": ["keys"]}]}`:  true,
		`{"repo": "o/r", "approvals_if_changed": [{"by": "ann", "paths": ["keys"]}]}`: false,
		`{"repo": "o/r", "approval_if_changed": [{"who": "ann", "paths": ["keys"]}]}`: false,
	} {
		if err := os.WriteFile(path, []byte(`{"forge": "http://127.0.0.1", "queues": [`+queue+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if c, err := read(path); (err == nil) != ok || ok && c.Queues[0].Guards[0].By != "ann" {
			t.Errorf("%s: %+v %v", queue, c, err)
		}
	}
}
