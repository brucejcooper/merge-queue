// Package web is the queue's page: each queue in order, what each in it is doing, and the
// last that left it. GET / is for people, GET /status.json for programs (AAE's page).
package web

import (
	"encoding/json"
	"html/template"
	"net/http"
	"time"

	"git.8bitcloud.com/bruce/merge-queue/internal/queue"
)

// Queues are what the page shows.
type Queues []*queue.Queue

type view struct {
	Repo, Branch, Main, Error string
	Entries                   []entryView
	Gone                      []queue.Gone
}

type entryView struct {
	queue.Entry
	Place int
	Doing string
	Since string
}

func doing(e queue.Entry, now time.Time) (string, string) {
	ago := func(t time.Time) string { return now.Sub(t).Round(time.Second).String() }
	switch {
	case !e.Released.IsZero():
		return "passed: the forge merges it", ago(e.Released)
	case e.Passed:
		return "passed: merges when those ahead are in", ""
	case e.Held != "":
		return e.HeldWords(), ""
	case e.Trial != "":
		return "being checked as it merges", ago(e.Pushed)
	default:
		return "waiting for a check slot", ago(e.Joined)
	}
}

func (qs Queues) views() []view {
	var out []view
	now := time.Now()
	for _, q := range qs {
		s, err := q.Snapshot()
		v := view{Repo: s.Repo, Branch: s.Branch, Main: s.Main, Error: err}
		for i, e := range s.Entries {
			d, since := doing(e, now)
			v.Entries = append(v.Entries, entryView{Entry: e, Place: i + 1, Doing: d, Since: since})
		}
		for i := len(s.Gone) - 1; i >= 0 && len(v.Gone) < 20; i-- {
			v.Gone = append(v.Gone, s.Gone[i])
		}
		out = append(out, v)
	}
	return out
}

var page = template.Must(template.New("p").Funcs(template.FuncMap{
	"short": func(s string) string {
		if len(s) > 12 {
			return s[:12]
		}
		return s
	},
	"when": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<meta http-equiv="refresh" content="15"><title>Merge queue</title>
<style>body{font:15px system-ui,sans-serif;margin:1em;max-width:60em}table{border-collapse:collapse;width:100%}
td,th{text-align:left;padding:.3em .5em;border-bottom:1px solid #8884}.err{color:#b00}
@media(prefers-color-scheme:dark){body{background:#111;color:#ddd}a{color:#8af}}</style></head><body>
<h1>Merge queue</h1>
{{range .}}<h2>{{.Repo}} · {{.Branch}} <small>at {{short .Main}}</small></h2>
{{if .Error}}<p class="err">Last look failed: {{.Error}}</p>{{end}}
{{if .Entries}}<table><tr><th>#</th><th>Pull request</th><th>Doing</th><th>For</th></tr>
{{range .Entries}}<tr><td>{{.Place}}</td><td><a href="{{.URL}}">#{{.Number}}</a> {{.Title}}</td><td>{{.Doing}}</td><td>{{.Since}}</td></tr>{{end}}</table>
{{else}}<p>Empty.</p>{{end}}
{{if .Gone}}<h3>Lately left</h3><table>{{range .Gone}}<tr><td>#{{.Number}}</td><td>{{.Title}}</td><td>{{.Result}}: {{.Why}}{{if .Merge}} ({{short .Merge}}){{end}}</td><td>{{when .At}}</td></tr>{{end}}</table>{{end}}
{{end}}</body></html>`))

// ServeHTTP shows the queues.
func (qs Queues) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/status.json":
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(qs.views())
	case "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page.Execute(w, qs.views())
	case "/healthz":
		w.Write([]byte("ok\n"))
	default:
		http.NotFound(w, r)
	}
}
