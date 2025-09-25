package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var (
	cfgFile string
)

type Event struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Repo      Repo            `json:"repo"`
	Actor     Actor           `json:"actor"`
	Payload   json.RawMessage `json:"payload"`
	Public    bool            `json:"public"`
	CreatedAt time.Time       `json:"created_at"`
}

type Repo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type Actor struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

type PushEvent struct {
	RepositoryID int64  `json:"repository_id"`
	PushID       int64  `json:"push_id"`
	Size         int    `json:"size"`
	DistinctSize int    `json:"distinct_size"`
	Ref          string `json:"ref"`
	Head         string `json:"head"`
	Before       string `json:"before"`
	Commits      []struct {
		Sha      string `json:"sha"`
		Message  string `json:"message"`
		Distinct bool   `json:"distinct"`
		URL      string `json:"url"`
		Author   struct {
			Email string `json:"email"`
			Name  string `json:"name"`
		} `json:"author"`
	} `json:"commits"`
}

type IssuesEvent struct {
	Action string `json:"action"` // opened, closed, reopened, edited, etc.
	Issue  struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
	} `json:"issue"`
}

type WatchEvent struct {
	Action string `json:"action"`
}

type PullRequestEvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		Merged bool `json:"merged"`
	} `json:"pull_request"`
}

type ReleaseEvent struct {
	Action  string `json:"action"`
	Release struct {
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
	} `json:"release"`
}

type ForkEvent struct {
	Forkee struct {
		FullName string `json:"full_name"`
	} `json:"forkee"`
}

func NewRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "github-activity <username>",
		Short: "Show recent public GitHub activity for a user",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			username := args[0]
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			return run(ctx, username)
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	return cmd
}

func Execute() {
	if err := NewRootCmd().Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, username string) error {
	perPage := 10
	url := "https://api.github.com/users/" + username + "/events?per_page=" + strconv.Itoa(perPage)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("new request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "github-activity-cli")

	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("github api: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var events []Event
	if err := json.NewDecoder(resp.Body).Decode(&events); err != nil {
		return fmt.Errorf("decode events: %w", err)
	}
	if len(events) == 0 {
		return errors.New("no recent public events found")
	}

	for _, e := range events {
		line, ok := summarize(e)
		if !ok {
			continue
		}
		fmt.Println("- " + line)
	}

	if rl := resp.Header.Get("X-RateLimit-Remaining"); rl != "" {
		if reset := resp.Header.Get("X-RateLimit-Reset"); reset != "" {
			sec, _ := strconv.ParseInt(reset, 10, 64)
			resetAt := time.Unix(sec, 0).UTC().Format(time.RFC3339)
			_ = rl
			_ = resetAt

		}
	}

	return nil
}

func summarize(e Event) (string, bool) {
	repo := e.Repo.Name
	switch e.Type {

	case "PushEvent":
		var p PushEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", false
		}
		n := p.DistinctSize
		if n == 0 && len(p.Commits) > 0 {
			n = len(p.Commits)
		}
		if n == 0 {
			// Fallback to "pushed to" if we somehow can't count
			return fmt.Sprintf("Pushed to %s", repo), true
		}
		return fmt.Sprintf("Pushed %d %s to %s", n, pluralize(n, "commit", "commits"), repo), true

	case "IssuesEvent":
		var p IssuesEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", false
		}
		switch p.Action {
		case "opened":
			return fmt.Sprintf("Opened a new issue in %s (#{%d})", repo, p.Issue.Number), true
		case "closed":
			return fmt.Sprintf("Closed issue #{%d} in %s", p.Issue.Number, repo), true
		case "reopened":
			return fmt.Sprintf("Reopened issue #{%d} in %s", p.Issue.Number, repo), true
		default:
			return fmt.Sprintf("%s an issue in %s (#{%d})", title(p.Action), repo, p.Issue.Number), true
		}

	case "WatchEvent":
		// "WatchEvent" with action "started" == starred
		var p WatchEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", false
		}
		// We only care about "started"
		return fmt.Sprintf("Starred %s", repo), true

	case "PullRequestEvent":
		var p PullRequestEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", false
		}
		switch {
		case p.Action == "closed" && p.PullRequest.Merged:
			return fmt.Sprintf("Merged PR #%d in %s", p.Number, repo), true
		case p.Action == "opened":
			return fmt.Sprintf("Opened PR #%d in %s", p.Number, repo), true
		default:
			return fmt.Sprintf("%s PR #%d in %s", title(p.Action), p.Number, repo), true
		}

	case "ReleaseEvent":
		var p ReleaseEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", false
		}
		tag := p.Release.TagName
		if tag == "" {
			tag = p.Release.Name
		}
		return fmt.Sprintf("%s a release %q in %s", title(p.Action), tag, repo), true

	case "ForkEvent":
		var p ForkEvent
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return "", false
		}
		if p.Forkee.FullName != "" {
			return fmt.Sprintf("Forked %s to %s", repo, p.Forkee.FullName), true
		}
		return fmt.Sprintf("Forked %s", repo), true
	}

	return "", false
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func pluralize(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
