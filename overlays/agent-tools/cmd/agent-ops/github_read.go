package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/gh"
)

var githubRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9_.-]+$`)
var githubCommit = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

func githubRepoPath(repo string) (string, error) {
	if !githubRepo.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", fmt.Errorf("repo must be OWNER/NAME on github.com")
	}
	return "repos/" + repo, nil
}

func githubPRPath(argv []string) (string, error) {
	path, err := githubRepoPath(argv[0])
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(argv[1])
	if err != nil || n <= 0 {
		return "", fmt.Errorf("number must be a positive pull request number")
	}
	return path + "/pulls/" + argv[1], nil
}

func githubJSON(ctx context.Context, path string, out any) error {
	data, err := gh.Read(ctx, path, "application/vnd.github+json")
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

type githubPRIdentity struct {
	Base  struct{ SHA string } `json:"base"`
	Head  struct{ SHA string } `json:"head"`
	Files int                  `json:"changed_files"`
}

func githubPRDiff(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	path, err := githubPRPath(argv)
	var before, after githubPRIdentity
	var diff []byte
	if err == nil {
		err = githubJSON(ctx, path, &before)
	}
	if err == nil {
		diff, err = gh.Read(ctx, path, "application/vnd.github.diff")
	}
	if err == nil {
		err = githubJSON(ctx, path, &after)
	}
	if err == nil && (before.Base.SHA == "" || before.Head.SHA == "" || before != after) {
		err = fmt.Errorf("PR base or head changed or was missing; read the diff again")
	}
	if err == nil && (!utf8.Valid(diff) || strings.Count("\n"+string(diff), "\ndiff --git ") != before.Files ||
		(len(diff) != 0 && !strings.HasPrefix(string(diff), "diff --git "))) {
		err = fmt.Errorf("GitHub did not return a complete UTF-8 unified diff")
	}
	return cli.Report("github_pr_diff", map[string]any{"repo": argv[0], "number": argv[1],
		"base_sha": before.Base.SHA, "head_sha": before.Head.SHA, "diff": string(diff)}, err, 0, stdout, stderr)
}

func githubPages(ctx context.Context, path string) ([]json.RawMessage, error) {
	all := []json.RawMessage{}
	for page := 1; page <= 100; page++ {
		var batch []json.RawMessage
		if err := githubJSON(ctx, fmt.Sprintf("%s?per_page=100&page=%d", path, page), &batch); err != nil {
			return nil, err
		}
		if batch == nil {
			return nil, fmt.Errorf("GitHub returned a missing discussion page")
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("discussion exceeds 100 pages; no partial content returned")
}

func githubPRView(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	path, err := githubPRPath(argv)
	var pr map[string]json.RawMessage
	if err == nil {
		err = githubJSON(ctx, path, &pr)
	}
	if err == nil && len(pr) == 0 {
		err = fmt.Errorf("GitHub returned missing PR metadata")
	}
	result := map[string]any{"pull_request": pr}
	if err == nil {
		for _, collection := range []struct{ name, path string }{
			{"comments", "repos/" + argv[0] + "/issues/" + argv[1] + "/comments"},
			{"reviews", path + "/reviews"},
			{"review_comments", path + "/comments"},
		} {
			result[collection.name], err = githubPages(ctx, collection.path)
			if err != nil {
				break
			}
		}
	}
	return cli.Report("github_pr_view", result, err, 0, stdout, stderr)
}

// githubSearchPage is the most results GitHub gives in one page of a
// search, and githubSearchMax the most it gives for one search in all.
const githubSearchPage, githubSearchMax = 100, 1000

// githubFoundPR is one pull request a search found, without its body. A
// time GitHub gives as null is "".
type githubFoundPR struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	State   string `json:"state"` // open, closed or merged
	Author  string `json:"author"`
	Draft   bool   `json:"draft"`
	Created string `json:"created_at"`
	Updated string `json:"updated_at"`
	Closed  string `json:"closed_at"`
	Merged  string `json:"merged_at"`
}

// githubPRSearch prints the pull requests of repository argv[0] that match
// the search qualifiers argv[1], newest match first as GitHub orders them,
// up to argv[2] of them.
func githubPRSearch(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	found := githubPRsFound{PRs: []githubFoundPR{}}
	search := func() error {
		if _, err := githubRepoPath(argv[0]); err != nil {
			return err
		}
		limit, err := strconv.Atoi(argv[2])
		if err != nil || limit < 1 || limit > githubSearchMax {
			return fmt.Errorf("limit must be from 1 to %d, the most GitHub gives for one search", githubSearchMax)
		}
		query := url.Values{"q": {strings.TrimSpace("repo:" + argv[0] + " is:pr " + argv[1])},
			"per_page": {strconv.Itoa(githubSearchPage)}}
		for page, read := 1, githubSearchPage; read == githubSearchPage && len(found.PRs) < limit; page++ {
			query.Set("page", strconv.Itoa(page))
			if read, err = found.addPage(ctx, query); err != nil {
				return err
			}
		}
		found.PRs = found.PRs[:min(limit, len(found.PRs))]
		return nil
	}
	return cli.Report("github_pr_search", found, search(), 0, stdout, stderr)
}

// githubPRsFound is what a search found: how many pull requests match in
// all, whether GitHub's search timed out before reading them all, and
// those listed.
type githubPRsFound struct {
	Total      int             `json:"total_count"`
	Incomplete bool            `json:"incomplete_results"`
	PRs        []githubFoundPR `json:"pull_requests"`
}

// addPage appends the page of results query names, and returns how many it
// held: fewer than githubSearchPage on the last.
func (f *githubPRsFound) addPage(ctx context.Context, query url.Values) (int, error) {
	var page struct {
		Total      int  `json:"total_count"`
		Incomplete bool `json:"incomplete_results"`
		Items      []struct {
			githubFoundPR
			HTMLURL     string                 `json:"html_url"`
			User        struct{ Login string } `json:"user"`
			PullRequest struct {
				Merged string `json:"merged_at"`
			} `json:"pull_request"`
		} `json:"items"`
	}
	if err := githubJSON(ctx, "search/issues?"+query.Encode(), &page); err != nil {
		return 0, err
	}
	if page.Items == nil {
		return 0, fmt.Errorf("GitHub returned a search page without its items")
	}
	f.Total, f.Incomplete = page.Total, f.Incomplete || page.Incomplete
	for _, item := range page.Items {
		pr := item.githubFoundPR
		pr.URL, pr.Author, pr.Merged = item.HTMLURL, item.User.Login, item.PullRequest.Merged
		if pr.Merged != "" {
			pr.State = "merged"
		}
		f.PRs = append(f.PRs, pr)
	}
	return len(page.Items), nil
}

func githubFile(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	read := func() (any, error) {
		repo, err := githubRepoPath(argv[0])
		if err != nil {
			return nil, err
		}
		if !githubCommit.MatchString(argv[1]) {
			return nil, fmt.Errorf("commit must be a full 40-character SHA")
		}
		parts, err := githubFilePath(argv[2])
		if err != nil {
			return nil, err
		}
		var file struct {
			Type, Encoding, Content, SHA string
			Size                         *int64
			Submodule                    string `json:"submodule_git_url"`
		}
		if err := githubJSON(ctx, repo+"/contents/"+strings.Join(parts, "/")+"?ref="+argv[1], &file); err != nil {
			return nil, err
		}
		if file.Type != "file" || file.Submodule != "" || file.Encoding != "base64" || !githubCommit.MatchString(file.SHA) || file.Size == nil {
			return nil, fmt.Errorf("GitHub did not return a complete file with base64 content and blob identity; large or non-file content is unsupported")
		}
		content, err := base64.StdEncoding.DecodeString(file.Content)
		if err != nil || int64(len(content)) != *file.Size {
			return nil, fmt.Errorf("GitHub returned invalid or incomplete file content")
		}
		if !utf8.Valid(content) || strings.ContainsRune(string(content), '\x00') {
			return nil, fmt.Errorf("file is binary or is not UTF-8 text")
		}
		return map[string]any{"repo": argv[0], "commit": argv[1], "path": argv[2], "sha": file.SHA, "content": string(content)}, nil
	}
	result, err := read()
	return cli.Report("github_file", result, err, 0, stdout, stderr)
}

func githubFilePath(path string) ([]string, error) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\\x00\r\n") {
			return nil, fmt.Errorf("path must be a repository-relative file path without empty, dot or parent components")
		}
		parts[i] = url.PathEscape(part)
	}
	return parts, nil
}
