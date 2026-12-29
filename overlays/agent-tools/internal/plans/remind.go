package plans

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/env"
)

var notifiedAgent = regexp.MustCompile(`<summary>Agent "(.*)" finished</summary>`)

// Remind is `agent-plan remind`, a hook that asks for the judgement the
// plan needs at two moments, in the session's plan alone:
//
//   - When a sub-agent has finished, it asks the coordinator to check the
//     report and log the part's outcome: on Claude Code's UserPromptSubmit
//     carrying a background sub-agent's task-notification, its PostToolUse
//     of a foreground Agent call, and Codex's PostToolUse of wait_agent.
//     Claude Code's and Codex's SubagentStop speak only to the sub-agent,
//     so they are not used.
//   - Around a compaction, it asks for what the plan does not yet record:
//     on Claude Code's PreCompact, whose output becomes the compaction's
//     instructions, as text for the summary to keep; and after one, where
//     the harness cannot add context before it, on Codex's SessionStart
//     from a compaction, with the plan's brief.
//
// On any other UserPromptSubmit of the main thread the prompt is the
// operator's own: it keeps each http(s) address in it as a reference of the
// plan. Codex sends a sub-agent's turns with agent_id.
//
// On every prompt of the main thread, task-notifications included, it
// names the gaps the plan's status shows (Status.Gaps), so the agent logs
// what it missed without running status.
//
// On Claude Code's PostToolUse of the main thread's Agent call starting a
// design-reviewer, background or foreground, it records
// design-review-started in the session's plan (reviewPlan), which the
// guard holds edits on until it is answered (PendingPlanReviewOf). A
// sub-agent's call, which carries agent_id, records nothing.
//
// On every prompt of the main thread, task-notifications included, it
// delivers the results of the session's sign-passes that it has not yet
// received (see DeliverSigns).
//
// A line the operator ran with ! in Codex is filed on its UserPromptSubmit,
// as handoff.go says. harness, "claude" or "codex", says whose transcript
// the input names.
//
// On Claude Code's Stop of the main thread in zellij, it marks the pane
// while the plan has questions the operator can answer (markQuestions).
//
// It returns the hook's output, or nothing, on any error too.
func (c Config) Remind(ctx context.Context, input []byte, harness string) []byte {
	var hook hookTranscript
	if json.Unmarshal(input, &hook) != nil {
		return nil
	}
	if harness == "claude" {
		if mark := c.markQuestions(ctx, hook); mark != nil {
			return mark
		}
	}
	out := c.remind(ctx, input)
	if harness == "codex" {
		if failed := c.fileFailedLines(ctx, hook, time.Now()); failed != "" {
			out = WithContext(out, input, failed)
		}
	}
	if signs := c.remindSigns(ctx, input, time.Now()); signs != "" {
		return WithContext(out, input, signs)
	}
	return out
}

// markQuestions is the Stop output that has Claude Code send its terminal a
// notification of the plan's open questions, or nil. Zellij marks the pane
// as needing the operator until they visit it, and may pass the
// notification on to the terminal it runs in; every Stop sends it again
// while a question is open.
func (c Config) markQuestions(ctx context.Context, in hookTranscript) []byte {
	if in.Event != "Stop" || in.AgentID != "" || env.From(ctx).Get("ZELLIJ") == "" {
		return nil
	}
	questions, _ := c.countOpen(ctx, in.SessionID, in.Cwd)
	if questions == 0 {
		return nil
	}
	data, _ := json.Marshal(map[string]string{
		"terminalSequence": "\x1b]777;notify;Claude Code;" + questionsText(questions) + "\a"})
	return data
}

// remind is Remind but for the sign-passes.
func (c Config) remind(ctx context.Context, input []byte) []byte {
	var in struct {
		Event        string          `json:"hook_event_name"`
		SessionID    string          `json:"session_id"`
		AgentID      string          `json:"agent_id"` // a sub-agent's, in Claude Code and Codex
		Cwd          string          `json:"cwd"`
		Prompt       string          `json:"prompt"`
		ToolName     string          `json:"tool_name"`
		ToolInput    json.RawMessage `json:"tool_input"`
		ToolResponse json.RawMessage `json:"tool_response"`
		Source       string          `json:"source"`
	}
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	// The plan's file, found once it is needed: most events need none.
	file, looked := "", false
	var found Plan
	plan := func() string {
		if looked {
			return file
		}
		looked = true
		top, _ := checkout(ctx, in.Cwd)
		if p, _, ok := c.Locate(ctx, in.SessionID, top); ok {
			found, file = p, p.File()
		}
		return file
	}
	finished := func(what string) string {
		return fmt.Sprintf("Sub-agent %sfinished. Check its report as the coordinate-subagents skill's \"Check every report\" says "+
			"before relaying any of it, then log its part's outcome in %s: `done` once it passes, or `blocked` or `abandoned`.",
			what, plan())
	}
	var context string
	switch {
	case in.Event == "UserPromptSubmit" && strings.HasPrefix(in.Prompt, "<task-notification>"):
		if m := notifiedAgent.FindStringSubmatch(in.Prompt); m != nil {
			context = finished(fmt.Sprintf("%q ", m[1])) + c.pendingReviewHint(in.SessionID)
		}
	case in.Event == "UserPromptSubmit" && in.AgentID == "":
		// The operator's own prompt: its addresses are references of the plan.
		if plan() != "" {
			recordReferences(found, in.Prompt, time.Now())
		}
	case in.Event == "PostToolUse" && (in.ToolName == "Agent" || in.ToolName == "Task"):
		review := c.recordDesignReview(in.SessionID, in.AgentID, in.ToolInput)
		// The reminders name the plan that holds the start.
		found, file, looked = review.locate(found, file, looked)
		what, synchronous := finishedAgent(in.ToolInput, in.ToolResponse)
		if context = review.context(what, synchronous, finished); context == "" {
			return nil
		}
	case in.Event == "PostToolUse" && in.ToolName == "wait_agent":
		context = finished("")
	case in.Event == "PreCompact":
		return preCompactPlan(plan())
	case in.Event == "SessionStart" && in.Source == "compact":
		file := plan()
		context = compactedPlan(file, found)
	default:
		return nil
	}
	if plan() == "" {
		return nil
	}
	return reminderContext(in.Event, in.AgentID, found, context)
}

func reminderContext(event, agentID string, found Plan, context string) []byte {
	if event == "UserPromptSubmit" && agentID == "" {
		context = withStatusGaps(found, context)
	}
	if context == "" {
		return nil
	}
	data, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": context}})
	return data
}

func withStatusGaps(found Plan, context string) string {
	s, err := found.Status()
	if err != nil {
		return context
	}
	gaps := s.GapsText()
	if gaps == "" {
		return context
	}
	if context == "" {
		return gaps
	}
	return context + "\n\n" + gaps
}

func compactedPlan(file string, found Plan) string {
	context := fmt.Sprintf("The conversation was compacted. Bring %s up to date before going on: log the steps done or "+
		"verified, the decisions, findings and sub-agent outcomes it does not yet record.", file)
	if file == "" {
		return context
	}
	if brief, err := found.Brief(time.Now()); err == nil {
		context += "\n\n" + brief
	}
	return context
}

func finishedAgent(inputJSON, responseJSON json.RawMessage) (string, bool) {
	var response struct {
		IsAsync bool `json:"isAsync"`
	}
	var call struct {
		Description string `json:"description"`
	}
	json.Unmarshal(responseJSON, &response)
	json.Unmarshal(inputJSON, &call)
	if response.IsAsync {
		return "", false
	}
	what := ""
	if call.Description != "" {
		what = fmt.Sprintf("%q ", call.Description)
	}
	return what, true
}

// pendingReviewHint is what a task-notification's reminder adds while the
// session has design reviews pending: how to answer each, for the case
// that the sub-agent was the reviewer, since the notification names neither
// the agent's type nor its plan, and reviews described alike cannot be
// told apart.
func (c Config) pendingReviewHint(session string) string {
	hint := ""
	for _, r := range c.pendingReviews(session) {
		hint += " " + AnswerHint(r.Plan)
	}
	if hint == "" {
		return ""
	}
	return " If it was a design reviewer:" + hint
}

// designReviewStart is what recordDesignReview did: the plan it recorded
// the start in, if found, and either how to answer the review (held) or
// why its start was not recorded (unrecorded).
type designReviewStart struct {
	plan       Plan
	found      bool
	held       string
	unrecorded string
}

// recordDesignReview records design-review-started for the main thread's
// Agent call whose input starts a design-reviewer, at a background
// review's start and a foreground one's end, in a plan whose SESSIONS name
// the session (reviewPlan); the guard holds edits until it is answered
// (PendingPlanReviewOf). Any other call records nothing.
func (c Config) recordDesignReview(session, agentID string, input json.RawMessage) designReviewStart {
	var call struct {
		Description  string `json:"description"`
		Prompt       string `json:"prompt"`
		SubagentType string `json:"subagent_type"`
	}
	json.Unmarshal(input, &call)
	if call.SubagentType != "design-reviewer" || agentID != "" {
		return designReviewStart{}
	}
	p, ok := c.reviewPlan(session, call.Prompt)
	if !ok {
		return designReviewStart{}
	}
	start := designReviewStart{plan: p, found: true}
	// A summary holds one line; the description's first stands for it.
	summary, _, _ := strings.Cut(call.Description, "\n")
	if _, err := p.Record("", Event{Kind: DesignReviewStarted, Session: session, Summary: strings.TrimSpace(summary)}, time.Now()); err != nil {
		start.unrecorded = fmt.Sprintf("The design review's start was not recorded in %s (%v), so the guard holds no edit for it. "+
			"Make no change until its report is in and its findings are settled in the plan.", p.File(), err)
	} else {
		start.held = AnswerHint(p)
	}
	return start
}

// locate is remind's plan (found, its file, and whether it was looked
// for), moved to the plan s recorded the start in, if any.
func (s designReviewStart) locate(found Plan, file string, looked bool) (Plan, string, bool) {
	if !s.found {
		return found, file, looked
	}
	return s.plan, s.plan.File(), true
}

// context is the reminder for an Agent call that recorded s, whose
// description is what and which ran in the foreground if synchronous;
// finished is the ordinary reminder. A background call is reminded only of
// a start that was not recorded.
func (s designReviewStart) context(what string, synchronous bool, finished func(string) string) string {
	switch {
	case !synchronous:
		return s.unrecorded
	case s.held != "":
		// A review answers with its own event, not a part's outcome.
		return fmt.Sprintf("Design reviewer %sfinished. Check its report as the coordinate-subagents skill's "+
			"\"Check every report\" says, then settle its findings in the plan. %s", what, s.held)
	default:
		return strings.TrimSpace(s.unrecorded + " " + finished(what))
	}
}

func preCompactPlan(p string) []byte {
	if p != "" {
		return []byte(fmt.Sprintf("Keep in the summary the path of the plan, %s, and everything since it was last brought "+
			"up to date that it does not yet record: steps done or verified, decisions, findings, sub-agent outcomes and "+
			"questions for the operator, so it can be brought up to date first thing after the compaction.", p))
	}
	return nil
}
