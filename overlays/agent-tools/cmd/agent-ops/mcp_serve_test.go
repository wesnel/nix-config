package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// heldGitHub stands in for GitHub, which a test must not reach, for
// github_profile: it holds the request for the login "held" open until
// release, or until the server drops it, and answers any other at once.
type heldGitHub struct {
	// arrived gets a value when the held request reaches GitHub, and
	// dropped when the server gives the request up before release.
	arrived, dropped chan struct{}
	release          func()
}

// heldClient is a client of a server whose GitHub is the heldGitHub it
// returns with it.
func heldClient(t *testing.T) (*mcpClient, *heldGitHub) {
	t.Helper()
	f, gh := heldFixture(t)
	c := f.start(t)
	// A test that fails with its call still held lets it go before the
	// server, started above, is waited for.
	t.Cleanup(gh.release)
	return c, gh
}

// heldFixture is a fixture whose GitHub is the heldGitHub it returns with
// it.
func heldFixture(t *testing.T) (*mcpFixture, *heldGitHub) {
	t.Helper()
	f := newMCPFixture(t)
	released := make(chan struct{})
	gh := &heldGitHub{arrived: make(chan struct{}, 1), dropped: make(chan struct{}, 1),
		release: sync.OnceFunc(func() { close(released) })}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct{ Login string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Header.Get("Authorization") != "Bearer "+fakeToken {
			t.Errorf("unexpected request, or one without the test login: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Variables.Login == "held" {
			gh.arrived <- struct{}{}
			select {
			case <-released:
			case <-r.Context().Done():
				gh.dropped <- struct{}{}
				return
			}
		}
		io.WriteString(w, `{"data": {"user": {"name": "Ada Lovelace", "pronouns": "she/her"}}}`)
	}))
	t.Cleanup(server.Close)
	for i, entry := range f.env {
		if strings.HasPrefix(entry, serveMCPEnv+"=") {
			f.env[i] = serveMCPEnv + "=" + server.URL
		}
	}
	return f, gh
}

// goneClient is a server's output once its client has gone: no reply can
// be written.
type goneClient struct{}

var errClientGone = errors.New("the client is gone")

func (goneClient) Write([]byte) (int, error) { return 0, errClientGone }

// profile is a tools/call for github_profile of login.
func profile(login string) map[string]any {
	return map[string]any{"name": "github_profile", "arguments": map[string]any{"login": login}}
}

// ended fails the test unless the server, its input closed, stops without
// another reply.
func (c *mcpClient) ended(t *testing.T) {
	t.Helper()
	c.in.Close()
	if line, err := c.receive(t); err != io.EOF {
		t.Errorf("the server wrote %q (%v) after its last request's reply, want nothing more", line, err)
	}
}

// One session's tool calls, and its sub-agents', share a server: a long
// call, such as a review, holds up no other, and one its client gives up is
// stopped.
func TestServe(t *testing.T) {
	t.Parallel()

	t.Run("a second call is answered while the first is still running", func(t *testing.T) {
		t.Parallel()
		c, gh := heldClient(t)
		first := c.request(t, "tools/call", profile("held"))
		await(t, "the first call to reach GitHub", gh.arrived)
		second := c.request(t, "tools/call", profile("ada"))
		var result struct{ IsError bool }
		if r := c.reply(t, second); r.Error != nil || json.Unmarshal(r.Result, &result) != nil || result.IsError {
			t.Errorf("the second call's reply is %s, error %+v", r.Result, r.Error)
		}
		gh.release()
		if r := c.reply(t, first); r.Error != nil || json.Unmarshal(r.Result, &result) != nil || result.IsError {
			t.Errorf("the first call's reply is %s, error %+v", r.Result, r.Error)
		}
	})

	t.Run("a cancelled call's request to GitHub is dropped, and it gets no reply", func(t *testing.T) {
		t.Parallel()
		c, gh := heldClient(t)
		// The same tool, not cancelled, is answered: the absence below is
		// the cancellation's doing.
		c.call(t, "tools/call", profile("ada"))
		cancelled := c.request(t, "tools/call", profile("held"))
		await(t, "the call to reach GitHub", gh.arrived)
		c.send(t, map[string]any{"method": "notifications/cancelled", "params": map[string]any{"requestId": cancelled}})
		await(t, "the cancelled call's request to GitHub to be dropped", gh.dropped)
		c.call(t, "ping", map[string]any{})
		c.ended(t)
	})

	t.Run("a cancellation that names no running call stops none", func(t *testing.T) {
		t.Parallel()
		c, gh := heldClient(t)
		running := c.request(t, "tools/call", profile("held"))
		await(t, "the call to reach GitHub", gh.arrived)
		c.send(t, map[string]any{"method": "notifications/cancelled", "params": map[string]any{"requestId": running + 100}})
		// The ping's reply shows the server read the cancellation before it.
		c.call(t, "ping", map[string]any{})
		gh.release()
		var result struct{ IsError bool }
		if r := c.reply(t, running); r.Error != nil || json.Unmarshal(r.Result, &result) != nil || result.IsError {
			t.Errorf("the running call's reply is %s, error %+v", r.Result, r.Error)
		}
	})

	t.Run("a request with a running call's ID is refused, and that call still answered", func(t *testing.T) {
		t.Parallel()
		c, gh := heldClient(t)
		running := c.request(t, "tools/call", profile("held"))
		await(t, "the call to reach GitHub", gh.arrived)
		c.send(t, map[string]any{"id": running, "method": "tools/call", "params": profile("ada")})
		if r := c.reply(t, running); r.Error == nil || r.Error.Code != -32600 {
			t.Errorf("the second request's reply is %s, error %+v, want error -32600", r.Result, r.Error)
		}
		gh.release()
		var result struct{ IsError bool }
		if r := c.reply(t, running); r.Error != nil || json.Unmarshal(r.Result, &result) != nil || result.IsError {
			t.Errorf("the running call's reply is %s, error %+v", r.Result, r.Error)
		}
	})

	t.Run("a reply that cannot be written stops the running calls and the server", func(t *testing.T) {
		t.Parallel()
		f, gh := heldFixture(t)
		ctx := f.context(t)
		in, client := io.Pipe()
		t.Cleanup(func() { client.Close() })
		served := make(chan error, 1)
		go func() { served <- serveMCP(ctx, in, goneClient{}) }()
		t.Cleanup(gh.release)
		c := &mcpClient{in: client}
		c.request(t, "tools/call", profile("held"))
		await(t, "the call to reach GitHub", gh.arrived)
		c.request(t, "ping", map[string]any{})
		await(t, "the running call's request to GitHub to be dropped", gh.dropped)
		if err := await(t, "the server to stop", served); !errors.Is(err, errClientGone) {
			t.Errorf("the server stopped with %v, want the error writing the reply", err)
		}
	})

	t.Run("a call still running when the input ends is answered first", func(t *testing.T) {
		t.Parallel()
		c, gh := heldClient(t)
		running := c.request(t, "tools/call", profile("held"))
		await(t, "the call to reach GitHub", gh.arrived)
		c.in.Close()
		gh.release()
		c.reply(t, running)
		c.ended(t)
	})
}
