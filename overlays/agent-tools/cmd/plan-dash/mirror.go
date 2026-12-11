package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wesnel/agent-tools/internal/agentplans"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/export"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/repos"
	"github.com/wesnel/agent-tools/internal/space"
)

// readMirrorConfig reads into value agent-tools' config, the file the Env
// of ctx names.
func readMirrorConfig(ctx context.Context, value any) error {
	data, err := os.ReadFile(repos.Path(env.From(ctx)))
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func mirrorSession(ctx context.Context) (string, error) {
	harness, id := plans.EnvSession(env.From(ctx))
	if id == "" {
		return "", errors.New("no session identity: run the mirror from its owning Claude or Codex session")
	}
	return harness + ":" + id, nil
}

func sessionPlan(c plans.Config, session string) (string, error) {
	found, err := c.Find(plans.FindOptions{Session: session})
	if err != nil {
		return "", err
	}
	unique := map[string]bool{}
	for _, f := range found {
		unique[f.Plan] = true
	}
	if len(unique) != 1 {
		return "", fmt.Errorf("session matches %d plans: pass the current plan file explicitly", len(unique))
	}
	for file := range unique {
		return file, nil
	}
	return "", errors.New("no session plan")
}

func snapshot(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	session, err := mirrorSession(ctx)
	if err != nil {
		return cli.Report("plan-dash", nil, err, 0, stdout, stderr)
	}
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		return cli.Report("plan-dash", nil, err, 0, stdout, stderr)
	}
	file := ""
	all := false
	for _, arg := range args {
		if arg == "--open" {
			all = true
		} else {
			file = arg
		}
	}
	if len(args) == 0 {
		file, err = sessionPlan(c, session)
	}
	if err != nil {
		return cli.Report("plan-dash", nil, err, 0, stdout, stderr)
	}
	html, err := export.Mirror(ctx, c, file, time.Now())
	if err != nil {
		return cli.Report("plan-dash", nil, err, 0, stdout, stderr)
	}
	var result agentplans.Mirror
	if all {
		result, err = agentplans.PrepareAggregate(session, export.MirrorRevision(html), html)
	} else {
		p, openErr := c.Open(file)
		if openErr != nil {
			return cli.Report("plan-dash", nil, openErr, 0, stdout, stderr)
		}
		result, err = agentplans.PrepareMirror(session, p.File(), "Current plan", export.MirrorRevision(html), html)
	}
	return cli.Report("plan-dash", result, err, 0, stdout, stderr)
}

func mirrorClaim(ctx context.Context, release bool, stdout, stderr io.Writer) int {
	session, err := mirrorSession(ctx)
	status := "released"
	if err == nil {
		if release {
			err = agentplans.ReleaseAggregate(session)
		} else {
			status, err = agentplans.ClaimAggregate(session)
		}
	}
	targets, targetErr := agentplans.LoadTargets(env.From(ctx))
	err = errors.Join(err, targetErr)
	return cli.Report("plan-dash", struct {
		Status string `json:"status"`
		Page   string `json:"page"`
		Owner  string `json:"owner"`
	}{status, targets.ClaudePage, session}, err, 0, stdout, stderr)
}

func mirrorRecord(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) int {
	data, err := io.ReadAll(io.LimitReader(stdin, 2<<20))
	if err == nil {
		err = guard.RecordMirror(ctx, data)
	}
	return cli.Report("plan-dash", nil, err, 0, stdout, stderr)
}

// A reminder runs only on a user turn or session start; publication never
// runs in a hook and cannot recursively cause another model turn.
func mirrorRemind(ctx context.Context, stdin io.Reader, stdout io.Writer) int {
	data, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return 0
	}
	var event struct {
		Event   string `json:"hook_event_name"`
		Session string `json:"session_id"`
		Agent   string `json:"agent_id"`
	}
	if json.Unmarshal(data, &event) != nil || event.Agent != "" || event.Event != "SessionStart" && event.Event != "UserPromptSubmit" {
		return 0
	}
	var config struct {
		AgentPlans struct {
			Enable bool `json:"enable"`
		} `json:"agentPlans"`
	}
	// The target config and reminder enablement share the generated config.
	if readMirrorConfig(ctx, &config) != nil || !config.AgentPlans.Enable {
		return 0
	}
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		return 0
	}
	session, err := mirrorSession(ctx)
	if err != nil || event.Session == "" || !strings.HasSuffix(session, ":"+event.Session) {
		return 0
	}
	_, err = sessionPlan(c, session)
	if err != nil {
		return 0
	}
	const notice = "Keep the current plan mirror updated at this turn's checkpoints using the plan-mirrors skill. Plan files remain authoritative; publication is best effort and a refusal must not be bypassed."
	_, _ = stdout.Write(plans.WithContext(nil, data, notice))
	return 0
}

// refresh publishes the aggregate and reports what changed, holding
// refresh.lock across both for every result, so the outcome one refresh
// reports is never replaced by another's in between.
func refresh(ctx context.Context, stdout, stderr io.Writer) int {
	var result refreshResult
	unlock, err := lockRefresh(ctx)
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		result, err = refreshResult{Result: space.Result{Status: "busy"}}, nil
	case err == nil:
		defer unlock()
		result, err = refreshPage(ctx)
	}
	return reportChanged(agentplans.RefreshStateFile(env.From(ctx)), result, err, stdout, stderr)
}

// lockRefresh takes refresh.lock and returns what releases it. It fails
// with syscall.EWOULDBLOCK where another refresh holds it.
func lockRefresh(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(agentplans.Dir(env.From(ctx)), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(agentplans.Dir(env.From(ctx)), "refresh.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, err
	}
	// Unlocked explicitly: closing alone keeps the lock while a process
	// started meanwhile still holds a copy of the descriptor before its exec.
	return func() {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		lock.Close()
	}, nil
}

func refreshPage(ctx context.Context) (refreshResult, error) {
	targets, err := agentplans.LoadTargets(env.From(ctx))
	if err != nil {
		return refreshResult{}, err
	}
	if targets.SpacePage == "" {
		return refreshResult{Result: space.Result{Status: "unconfigured"}}, nil
	}
	c, err := plans.Load(env.From(ctx))
	if err != nil {
		return refreshResult{}, err
	}
	html, err := export.Mirror(ctx, c, "", time.Now())
	if err != nil {
		return refreshResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	revision := export.MirrorRevision(html)
	p := space.Publisher{Dial: space.Codex(agentplans.Dir(env.From(ctx))), StateFile: agentplans.SpaceStateFile(env.From(ctx)), Dir: agentplans.Dir(env.From(ctx)), Revision: revision}
	result, err := p.Publish(ctx, targets.SpacePage, html)
	return refreshResult{result, len(html), revision}, err
}

// refreshOutcome is what one refresh printed and its exit status, as
// reportChanged keeps it.
type refreshOutcome struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// reportChanged reports result and err as cli.Report does, each on one
// line, but only when that differs from the outcome file holds, which it
// then replaces. An unchanged outcome prints nothing and keeps its exit
// status, so the launchd job running refresh every few minutes logs each
// change once, as one line; an outcome it cannot keep, every run, as one
// line on stderr. A busy result prints nothing and leaves the
// file alone: the refresh holding the lock reports its own outcome.
func reportChanged(file string, result refreshResult, err error, stdout, stderr io.Writer) int {
	if err == nil && result.Status == "busy" {
		return 0
	}
	var out, errout bytes.Buffer
	code := cli.Report("plan-dash", result, err, 0, &out, &errout)
	// Kept as printed, so outcomes that differ only in their line breaks
	// still differ.
	now := refreshOutcome{code, out.String(), errout.String()}
	var last refreshOutcome
	if data, rerr := os.ReadFile(file); rerr == nil && json.Unmarshal(data, &last) == nil && last == now {
		return code
	}
	data, merr := json.Marshal(now)
	if merr == nil {
		merr = replaceFile(file, append(data, '\n'))
	}
	if merr != nil {
		// Still one line, which the launchd log takes from both streams:
		// why the outcome was not kept, then the outcome.
		printed := strings.TrimSuffix(oneLine(out.Bytes())+oneLine(errout.Bytes()), "\n")
		fmt.Fprintf(stderr, "plan-dash: keeping the refresh outcome: %s; outcome: %s\n", merr, strings.ReplaceAll(printed, "\n", "; "))
		return max(code, 1)
	}
	io.WriteString(stdout, oneLine(out.Bytes()))
	io.WriteString(stderr, oneLine(errout.Bytes()))
	return code
}

// oneLine is what cli.Report printed as one line: JSON compacted, and an
// error's lines, which errors.Join gives it, joined by "; ".
func oneLine(printed []byte) string {
	if len(printed) == 0 {
		return ""
	}
	var b bytes.Buffer
	if json.Compact(&b, printed) == nil {
		return b.String() + "\n"
	}
	return strings.ReplaceAll(strings.TrimSuffix(string(printed), "\n"), "\n", "; ") + "\n"
}

// replaceFile replaces file with data by renaming a new file over it, so a
// reader never sees it half written.
func replaceFile(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

// refreshResult is what refresh did, with the size and export.MirrorRevision
// of the HTML it published or found already published; Bytes and Revision
// are empty where it rendered none. Revision tells apart two pages of the
// same size, so reportChanged reports each.
type refreshResult struct {
	space.Result
	Bytes    int    `json:"bytes,omitempty"`
	Revision string `json:"revision,omitempty"`
}
