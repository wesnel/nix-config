// Package gh talks to the GitHub API with the user's existing `gh` login.
package gh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
)

// githubAPI is where every call goes, with the user's token, unless its
// context names a test's server.
const githubAPI = "https://api.github.com"

type apiKey struct{}

// WithAPI is ctx with every call made with it sent to url, a test's own
// server, in place of GitHub's API. Only tests call it: the server
// receives the user's token. It is a context value, not an environment
// variable, so that nothing outside this process can redirect the token.
func WithAPI(ctx context.Context, url string) context.Context {
	return context.WithValue(ctx, apiKey{}, strings.TrimSuffix(url, "/"))
}

// api is where a call made with ctx goes: WithAPI's server, else GitHub's.
func api(ctx context.Context) string {
	if url, ok := ctx.Value(apiKey{}).(string); ok {
		return url
	}
	return githubAPI
}

// Outside is where agent-pr runs gh: gh calls git with the repository's own
// config and hooks when started inside one, and agent-pr names the repository
// explicitly instead.
var Outside = os.TempDir()

var (
	kept   login
	client = &http.Client{Timeout: 2 * time.Minute}
)

// login is what `gh auth token` printed, kept from the first call it
// succeeds for. A failure is not kept, since a long-lived process cancels
// calls: the next call asks gh again.
type login struct {
	mu    sync.Mutex
	token string
}

// get is the login kept, or else what `gh auth token` prints with ctx's
// Env, which it keeps.
func (l *login) get(ctx context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.token != "" {
		return l.token, nil
	}
	out, err := Command(ctx, "auth", "token").Output()
	if err != nil {
		return "", fmt.Errorf("no GitHub login: `gh auth token` failed: %w", err)
	}
	l.token = strings.TrimSpace(string(out))
	return l.token, nil
}

// Command is gh with args, killed when ctx is done, run in Outside with the
// variables of ctx's Env and the gh its $PATH finds.
func Command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := env.Command(ctx, "gh", args...)
	cmd.Dir = Outside
	return cmd
}

// Token is $GH_TOKEN or $GITHUB_TOKEN of ctx's Env, or else this process's
// login, kept from the first call gh gives it to, with that ctx's Env.
func Token(ctx context.Context) (string, error) {
	e := env.From(ctx)
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if v := e.Get(name); v != "" {
			return v, nil
		}
	}
	return kept.get(ctx)
}

// defaultVersion is the REST API version every call but RESTVersion's asks
// for.
const defaultVersion = "2022-11-28"

// do sends a request for path, under api(ctx), returning the reply's body
// and headers. It gives the request up when ctx is done.
func do(ctx context.Context, method, path string, body any, accept, version string, transport *http.Client, limit int64) ([]byte, http.Header, error) {
	path = "/" + strings.TrimPrefix(path, "/")
	url := api(ctx) + path
	tok, err := Token(ctx)
	if err != nil {
		return nil, nil, err
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := transport.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	var source io.Reader = resp.Body
	if limit > 0 {
		source = io.LimitReader(source, limit+1)
	}
	data, err := io.ReadAll(source)
	if err != nil {
		return nil, nil, err
	}
	if limit > 0 && int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("GitHub response exceeds %d bytes; no partial content returned", limit)
	}
	if resp.StatusCode >= 300 {
		return nil, nil, &StatusError{resp.StatusCode, fmt.Sprintf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(data)))}
	}
	return data, resp.Header, nil
}

// Scopes is what GitHub's X-OAuth-Scopes header says Token(ctx) may do, as
// a reply to GET /user carries it. known is false where the reply has no
// such header: GitHub sends it for OAuth and classic tokens, and a
// fine-grained token's access is not a list of scopes.
func Scopes(ctx context.Context) (scopes []string, known bool, err error) {
	_, header, err := do(ctx, "GET", "user", nil, "application/vnd.github+json", defaultVersion, client, 1<<20)
	if err != nil {
		return nil, false, err
	}
	values, known := header[http.CanonicalHeaderKey("X-OAuth-Scopes")]
	if !known {
		return nil, false, nil
	}
	for _, value := range values {
		for scope := range strings.SplitSeq(value, ",") {
			if scope = strings.TrimSpace(scope); scope != "" {
				scopes = append(scopes, scope)
			}
		}
	}
	return scopes, true, nil
}

// StatusError is a reply from GitHub with a status of 300 or above.
type StatusError struct {
	Code int
	msg  string
}

func (e *StatusError) Error() string { return e.msg }

var slugURL = regexp.MustCompile(`^(?:git@github\.com:|ssh://git@github\.com/|https://github\.com/)([^/]+)/(.+?)(?:\.git)?/?$`)

// Slug returns owner/name for a GitHub remote URL, or "" for any other URL.
func Slug(url string) string {
	if m := slugURL.FindStringSubmatch(url); m != nil {
		return m[1] + "/" + m[2]
	}
	return ""
}

// REST sends a JSON body (nil for none) and decodes the reply into out (nil
// to discard). Every call here authenticates with Token(ctx).
func REST(ctx context.Context, method, path string, body, out any) error {
	return RESTVersion(ctx, defaultVersion, method, path, body, out)
}

// RESTVersion is REST for an endpoint GitHub serves only under a later API
// version, named in GitHub's documentation of the endpoint.
func RESTVersion(ctx context.Context, version, method, path string, body, out any) error {
	data, _, err := do(ctx, method, path, body, "application/vnd.github+json", version, client, 0)
	if err != nil || out == nil || len(data) == 0 {
		return err
	}
	return json.Unmarshal(data, out)
}

// Raw returns a GET response body as is, following redirects.
func Raw(ctx context.Context, path string) ([]byte, error) {
	data, _, err := do(ctx, "GET", path, nil, "application/vnd.github+json", defaultVersion, client, 0)
	return data, err
}

// Read returns at most 16 MiB from an API path, refusing redirects and
// oversized responses instead of following URLs or returning partial content.
func Read(ctx context.Context, path, accept string) ([]byte, error) {
	transport := *client
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	data, _, err := do(ctx, "GET", path, nil, accept, defaultVersion, &transport, 16<<20)
	return data, err
}

// GraphQL runs a query and decodes its data into out.
func GraphQL(ctx context.Context, query string, variables map[string]any, out any) error {
	data, _, err := do(ctx, "POST", "graphql", map[string]any{"query": query, "variables": variables}, "application/json", defaultVersion, client, 0)
	if err != nil {
		return err
	}
	var reply struct {
		Data   json.RawMessage  `json:"data"`
		Errors []graphQLFailure `json:"errors"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return err
	}
	if len(reply.Errors) > 0 {
		return &graphQLError{data: reply.Data, failures: reply.Errors}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(reply.Data, out)
}

type graphQLFailure struct {
	Message string            `json:"message"`
	Type    string            `json:"type"`
	Path    []json.RawMessage `json:"path"`
}

type graphQLError struct {
	data     json.RawMessage
	failures []graphQLFailure
}

func (e *graphQLError) Error() string {
	messages := make([]string, len(e.failures))
	for i, failure := range e.failures {
		messages[i] = failure.Message
	}
	return "GraphQL: " + strings.Join(messages, "; ")
}

// DecodeMissingNodes decodes a GraphQL error's partial data only when every
// error is NOT_FOUND at an explicitly null node or nodes array entry.
// A nil error leaves out unchanged; all other errors remain failures.
func DecodeMissingNodes(err error, out any) error {
	if err == nil {
		return nil
	}
	var response *graphQLError
	if !errors.As(err, &response) {
		return err
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(response.data, &data) != nil {
		return err
	}
	var nodes []json.RawMessage
	if raw, exists := data["nodes"]; exists && json.Unmarshal(raw, &nodes) != nil {
		return err
	}
	for _, failure := range response.failures {
		if failure.Type != "NOT_FOUND" || !missingNode(data, nodes, failure.Path) {
			return err
		}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(response.data, out)
}

func missingNode(data map[string]json.RawMessage, nodes []json.RawMessage, path []json.RawMessage) bool {
	if len(path) == 0 {
		return false
	}
	var field string
	if json.Unmarshal(path[0], &field) != nil {
		return false
	}
	if field == "node" && len(path) == 1 {
		return bytes.Equal(bytes.TrimSpace(data[field]), []byte("null"))
	}
	if field != "nodes" || len(path) != 2 {
		return false
	}
	var index *int
	if json.Unmarshal(path[1], &index) != nil || index == nil || *index < 0 || *index >= len(nodes) {
		return false
	}
	return bytes.Equal(bytes.TrimSpace(nodes[*index]), []byte("null"))
}
