// merge-queue: the merge queue's service, and its override.
//
//	merge-queue -config /etc/merge-queue.json            the service
//	merge-queue override -forge URL -repo owner/name -pr N -reason "..."
//	                                                     (the token in $MERGE_QUEUE_TOKEN: the person's own)
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"git.8bitcloud.com/bruce/merge-queue/internal/forge"
	"git.8bitcloud.com/bruce/merge-queue/internal/gitx"
	"git.8bitcloud.com/bruce/merge-queue/internal/queue"
	"git.8bitcloud.com/bruce/merge-queue/internal/web"
)

type config struct {
	Forge     string `json:"forge"`      // https://git.example.org
	Logs      string `json:"logs"`       // where a failed check's log is asked (design.md D9); empty: forge
	TokenFile string `json:"token_file"` // the queue account's token
	Account   string `json:"account"`    // the queue account: write on each repository, for its status
	// The trials' account, which only reads each repository: its fork holds the trials, and their
	// check pull requests are its own (design.md D7). Empty: the queue account (not for a real forge).
	TrialsAccount   string         `json:"trials_account"`
	TrialsTokenFile string         `json:"trials_token_file"`
	Email           string         `json:"email"`
	Listen          string         `json:"listen"`
	State           string         `json:"state"` // where each queue is kept
	Cache           string         `json:"cache"` // git's repositories
	Every           string         `json:"every"` // how often the forge is looked at: 30s
	Timeout         string         `json:"timeout"`
	Page            string         `json:"page"`
	Queues          []queue.Config `json:"queues"`
}

// read is the configuration. A key it doesn't know is refused: what a misspelt one was to hold would go in, and nobody would hear of it.
func read(path string) (c config, err error) {
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	return c, d.Decode(&c)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "override" {
		os.Exit(override(os.Args[2:]))
	}
	path := flag.String("config", "/etc/merge-queue/config.json", "the configuration")
	flag.Parse()
	c, err := read(*path)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	tok, err := os.ReadFile(c.TokenFile)
	if err != nil {
		log.Fatalf("token: %v", err)
	}
	token := strings.TrimSpace(string(tok))
	every, err := time.ParseDuration(def(c.Every, "30s"))
	if err != nil {
		log.Fatalf("every: %v", err)
	}
	timeout, err := time.ParseDuration(def(c.Timeout, "90m"))
	if err != nil {
		log.Fatalf("timeout: %v", err)
	}
	f := &forge.Forgejo{URL: c.Forge, Logs: c.Logs, Token: token}
	var tf *forge.Forgejo
	trialsToken, trialsAccount := token, c.Account
	if c.TrialsAccount != "" {
		tt, err := os.ReadFile(c.TrialsTokenFile)
		if err != nil {
			log.Fatalf("the trials' token: %v", err)
		}
		trialsToken, trialsAccount = strings.TrimSpace(string(tt)), c.TrialsAccount
		tf = &forge.Forgejo{URL: c.Forge, Token: trialsToken}
	}
	lg := log.New(os.Stderr, "", 0)
	var qs web.Queues
	for _, qc := range c.Queues {
		qc.Timeout = timeout
		qc.Context = def(qc.Context, "merge-queue")
		qc.Branch = def(qc.Branch, "main")
		qc.ForkOwner = def(qc.ForkOwner, trialsAccount)
		qc.Page = def(qc.Page, c.Page)
		name := strings.ReplaceAll(qc.Repo, "/", "_") + "_" + qc.Branch
		_, repoName, _ := strings.Cut(qc.Repo, "/")
		g := &gitx.Git{Dir: filepath.Join(c.Cache, name), Token: trialsToken, Name: trialsAccount, Email: def(c.Email, trialsAccount+"@localhost"),
			Base: strings.TrimRight(c.Forge, "/") + "/" + qc.Repo + ".git", Fork: strings.TrimRight(c.Forge, "/") + "/" + qc.ForkOwner + "/" + repoName + ".git"}
		q := &queue.Queue{C: qc, F: f, G: g, File: filepath.Join(c.State, name+".json"), Log: lg}
		if tf != nil {
			q.T = tf
		}
		if err := q.Load(); err != nil {
			log.Fatalf("%s: %v", qc.Repo, err)
		}
		qs = append(qs, q)
	}
	if c.Listen != "" {
		go func() { log.Fatal(http.ListenAndServe(c.Listen, qs)) }()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	lg.Printf("merge-queue: %d queues, looking every %s", len(qs), every)
	for t := time.NewTicker(every); ; {
		for _, q := range qs {
			tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			q.Tick(tctx) // logs its own trouble, and shows it on the page
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func def(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// override lets one named pull request through without the queue's check, with a reason
// written on it first: the deliberate exception (REQ-10). It is the person's own token that
// sets the status, so the forge's record says who; the rule itself is never lifted, so
// nothing has to be put back. A commit that must go in is made a pull request first.
func override(args []string) int {
	fs := flag.NewFlagSet("override", flag.ExitOnError)
	forgeURL := fs.String("forge", "https://git.8bitcloud.com", "the forge")
	repo := fs.String("repo", "", "owner/name")
	pr := fs.Int64("pr", 0, "the pull request")
	reason := fs.String("reason", "", "why it goes in without the queue's check")
	context_ := fs.String("context", "merge-queue", "the queue's status")
	fs.Parse(args)
	token := os.Getenv("MERGE_QUEUE_TOKEN")
	if *repo == "" || *pr == 0 || strings.TrimSpace(*reason) == "" || token == "" {
		fmt.Fprintln(os.Stderr, "usage: MERGE_QUEUE_TOKEN=... merge-queue override -repo owner/name -pr N -reason \"why\"")
		return 2
	}
	f := &forge.Forgejo{URL: *forgeURL, Token: token}
	ctx := context.Background()
	p, err := f.Pull(ctx, *repo, *pr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := f.Comment(ctx, *repo, *pr, fmt.Sprintf("**Merge queue override** for %s: %s\n\nThis lets it merge without the queue's check. The branch moves outside the queue, which the queue says, and its checks of the others start again.", p.Head, *reason)); err != nil {
		fmt.Fprintln(os.Stderr, "the reason can't be written, so nothing is done:", err)
		return 1
	}
	if err := f.SetStatus(ctx, *repo, p.Head, forge.Status{Context: *context_, State: "success", Description: "override: " + *reason}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		// Refused, or the answer was lost: then the forge may have done it.
		said := "**Did the override go in?** That isn't known: the forge's answer to the status was lost. The commit's statuses say it, or the override can be given again."
		if code := forge.Code(err); code >= 400 && code < 500 {
			said = "**No override:** the forge didn't take the status, so nothing has changed."
		}
		if err := f.Comment(ctx, *repo, *pr, said); err != nil {
			fmt.Fprintln(os.Stderr, "and that can't be written on the pull request:", err)
		}
		return 1
	}
	fmt.Printf("#%d at %s may merge now, without the queue's check.\n", *pr, p.Head)
	return 0
}
