// Command agent-plan keeps agents' plan files and their append-only event
// logs. See the usage text.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/wesnel/agent-tools/internal/checkedfile"
	"github.com/wesnel/agent-tools/internal/cli"
	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/git"
	"github.com/wesnel/agent-tools/internal/guard"
	"github.com/wesnel/agent-tools/internal/plans"
	"github.com/wesnel/agent-tools/internal/prompttime"
	"github.com/wesnel/agent-tools/internal/refusal"
	quota "github.com/wesnel/agent-tools/internal/usage"
)

var usage = `agent-plan: agents' plan files and their append-only event logs.

A plan is files side by side in the plans directory: <time>-<slug>.<host>.org,
<time>-<slug>.<host>.<part>.org for each sub-agent's part, and
<time>-<slug>.<host>.log.org, its log, <time> being when new made it, as
YYYYMMDDHHMMSS; plans named YYYY-MM-DD-<slug> are read alike. Only
agent-tools writes a log, each command its own events: "agent-plan log"
those you log, step and new --template a step's planned, the guard's hooks
committed and pushed among theirs, agent-pr and git sign-pass theirs. The plans
directory and host come from "plans" in the user's agent-tools/config.json.
A command that would leave a plan file with structure drift it did not
have (see status) is refused and writes nothing.

  new --title T --slug S [--repo R]... [--branch BASE..BRANCH]... [--worktree DIR]...
      [--session HARNESS:ID]... [--harness H] [--template NAME] [--workstream NAME]
                     create a plan; prints its file, ID and log. --template
                     starts it with the entries of each section of
                     templates/NAME.org in the plans' repository, or
                     else NAME.org in plans.templates, the built-in ones.
                     The plan's WORKSTREAM, an id: link, names the
                     workstream --workstream names (a title, as
                     workstream list prints it, a slug or name, or its
                     file); without it,
                     that of the newest plan, any host's, whose branch
                     BRANCH or BASE is (main and master aside), or none
  new --parent PLAN --part P1 --title T [...]
                     create part P1's plan file beside its parent's; a part
                     is in its plan's workstream
  workstream new --title T [--summary S]
                     write a workstream, a line of work many plans share,
                     as workstream-<slug>.<host>.org beside the plans, the
                     slug made from T: an org-roam node holding T and the
                     summary alone, for a person to edit. Prints its file,
                     name and ID; where any host has that slug already,
                     prints that one, unchanged, as existed
  workstream list [--json]
                     every host's workstreams, by title
  log PLAN --item ID --kind KIND [--summary S] [--role R] [--agent A] [--branch B]
      [--commit SUBJECT | --revision REF] [--evidence E]
      [--review ROUND.ID --outcome O [--reopens ROUND.ID]] [--command CMD [--dir DIR]]
                     append an event about item ID to the plan's log, and
                     write a step's or part's heading keyword from its log.
                     observed requires summary or evidence and preserves
                     keywords, pending commands, checkpoints and stale state.
                     A handed-back event's --command is what the operator
                     runs next, in the absolute --dir if given. done is
                     refused on a VERIFIED item: log verified again for a
                     new commit. handed-back is refused on a step still
                     TODO. A finding-settled's --reopens names the earlier
                     finding its finding reports again; settling it fix
                     while that one was last settled fix is refused until
                     an observed event on the item with --review the new
                     finding holds the premise (--summary) and its probe
                     (--evidence). --revision
                     records an exact commit, by its full object ID in the
                     current worktree, deriving the subject. Its repository
                     label is origin's GitHub owner/name, else local/ and
                     the name of the repository's main checkout. Matching
                     by revision ignores it; status compares it for a
                     linked plan's done or verified event naming a
                     fixup's target:
                     different labels do not match, an empty one matches.
                     Applies to done and verified. --commit alone records
                     only a subject
  log PLAN --events-file F
                     log the events F holds, in order and in one call: each
                     line one JSON object whose keys are log's flags, as
                     {"item": "S1", "kind": "done", "revision": "HEAD"},
                     blank lines skipped. Each is checked as log checks it,
                     and one refused logs none, naming its line. A
                     hand-back, the only event with --command and --dir, is
                     logged alone. F is read as --text-file's file is
  commits [PLAN] [--repo OWNER/NAME] [--revision FULL-OID] [--item ID]
                     JSON exact associations from every readable host's plans,
                     or PLAN, matched by object ID and resolved through signing
                     rewrite aliases in all logs. --revision matches by
                     object ID alone; without it, --repo leaves out only
                     associations labelled with another repository. --item
                     requires PLAN. Subject-only events have no exact
                     association. No matches prints []. Each session a
                     commit names has its id, its harness where the plan's
                     or part's SESSIONS list it, and a Claude session
                     running here its name, from $HOME/.claude/sessions
  resolve-commit --revision FULL-OID [--repo OWNER/NAME]
                     JSON repository (the --repo given, if any),
                     original_revision and resolved revision, even without an
                     association. No alias leaves it unchanged
  waiting PLAN [--json]
                     pending hand-back commands, with their event ID and
                     directory. Observations and changes to plan text or
                     schedule leave them pending; progress settles them
  acknowledge PLAN EVENT --evidence TEXT
                     record the observed result of a pending command handoff,
                     deriving its item from EVENT. Executes nothing and
                     leaves step keywords unchanged. A retry returns the
                     existing acknowledgement; an obsolete handoff is refused
  audit [--json]     read all hosts' local plans without syncing or writing.
                     Typed diagnostics distinguish informational legacy form,
                     invalid historical references, drift and unreadable plans.
                     It names a log's done after verified on the same item
                     (done-after-verified) and handed-back on a step still
                     TODO (early-hand-back): a warning while the item is
                     still in the state that event left, with the log
                     command that settles it in this host's plans, and
                     info once a later event moved it on.
                     Of this host's plans it also warns on a working or
                     planning plan each of whose branches has a pull
                     request or hand-back of its own and is in origin/HEAD
                     of a clone its WORKTREES name that has the branch
                     (finished-open, with the set that settles it; or
                     merge-undetermined, naming why and with no command,
                     when for any branch no such clone is found or git
                     fails), and on a question titled "Retro:" or "Add
                     a review check" with no KIND in a plan not carried
                     (unmarked-retro), with the edit --kind retro that
                     marks it.
                     Exit 0 means the scan completed, including any findings;
                     an enumeration failure exits nonzero. Inspect drift with
                     status PLAN; preserve historical events as recorded
  find [--session ID] [--worktree DIR] [--branch B] [--chosen]
                     this host's plan files that match any one given (default:
                     this session, and the worktree and branch if a linked
                     worktree, never a repository's main checkout); --chosen
                     lists only the one file the hooks and the status line
                     take for the session and worktree, or none: of the
                     plans naming them, one not handed back, then the one
                     with the session's latest event, then the newest
  find --hook [--harness claude|codex]
                     the same for a SessionStart hook (reads stdin); Codex's
                     returns bounded plan context without changing sessions.
                     Claude is the default: after /clear or compaction it adds
                     brief --resume; as its SessionEnd hook, hands the plan of
                     a session /clear ends to the session it starts in the
                     same directory, and prints nothing
  worktrees --session HARNESS:ID
                     the worktrees in WORKTREES (not OWNERS) of this host's
                     plan files, parts' included, that name the session,
                     kept where the newest plan file naming the worktree
                     (as find --worktree matches it) names the session and
                     the newest OWNERS pair naming it, by any spelling,
                     gives it to main or there is none: one absolute path
                     per line, newest plan first, each once; nothing when
                     there are none. Main checkouts are included. A bare
                     ID is refused. Reads the plan files as they are, never
                     pulling first, as trash-scratch does
  goal PLAN [--part P1]
                     the goal statement, the text under "** Goal"
  status PLAN [--format org|json]
                     steps without done, done without verified, parts ready
                     to start, steps ready now (no open AFTER item, earlier
                     ORDERED siblings settled, not scheduled for later),
                     what still waits, keyword drift, property drift (a
                     WORKTREES, BRANCHES, PULL_REQUESTS or OWNERS value, or a
                     References entry or Related link, the log does not
                     give), Related links to no file-level ID of an Org file
                     in the plans' repository, another host's claim on PLAN
                     not yet settled, or PLAN's own claim and whether its
                     owner settled it (also in brief), and structure
                     drift (a top-level heading but one * Plan; a section
                     not a plan's, or twice; a heading under Goal, Related or
                     Verification; a References entry without a URL; an
                     entry of Steps, Distribution, Questions, Follow-ups or
                     Visuals without its ID; a question without a question's
                     keyword; a visual without its BRANCH; an ORDERED or Archive group with text or no
                     entries; a heading skipping a level; a heading line
                     inside a block; a block with no end; once per file,
                     the old form, item IDs in ID rather than CUSTOM_ID or
                     a plan's file without a file-level ID, which stays
                     readable and refuses no write)
  set PLAN NAME [VALUE...] [--part P1]
                     set WORKTREES, BRANCHES or PULL_REQUESTS of the plan's
                     file, or the part's, to the values, and log it; new,
                     own and the hooks log the changes they make. STATUS
                     (planning, reviewing-plan, working, reviewing,
                     handed-back or halted), SKILLS, REPOSITORIES, SESSIONS
                     and HARNESS are set the same way, with no log event
                     WORKSTREAM takes one title, slug, name or file from
                     workstream list, or no value to clear it; the plan alone owns it,
                     so --part is refused. Its first property event starts
                     tracking; repeated assignments of the same identity
                     preserve its label and add no further event
  unfile PLAN NAME VALUE --reason TEXT [--part P1]
                     remove VALUE, which a hook or an agent filed in the
                     wrong plan, from WORKTREES, BRANCHES or PULL_REQUESTS
                     of the plan's file, or the part's, and log the new
                     value with the reason, which names the plan it belongs
                     to; refused for a value the file does not hold
  questions PLAN [--all] [--waiting] [--kind QUESTIONKIND] [--json | --count]
                     the open questions the operator can answer now, by
                     priority, with their recommendations; --all adds the
                     parts', --waiting those that wait for an AFTER item: a
                     question until settled, a part or step until logged
                     done, verified or abandoned; --kind keeps one kind:
                     question (a plain one, with no KIND), retro or brag
  open [--plan PLAN]... [--workstream W]... [--repo R]... [--kind OKIND]
      [--since 'YYYY-MM-DD[ HH:MM]'] [--before 'YYYY-MM-DD[ HH:MM]'] [--json]
                     the open items of every host's plans, halted ones
                     included and marked, under a heading per workstream
                     (those of the newest plans first, then "none") and in
                     it per plan, naming its host, newest plan first (each
                     JSON item has its "host"): what waits on
                     the operator (a hand-back's command, a sign-pass not
                     yet run), the questions they can answer now, retro
                     proposals, brag items awaiting approval, ready steps
                     and open follow-ups, its parts'
                     included; --kind keeps one kind, --since those asked,
                     discovered or handed back since then and --before
                     those before then (a step's time is its first
                     event); --plan, --workstream (a title, slug
                     or name) and --repo (owner/name, or the name) each keep
                     the plans
                     any of their values names, and a PLAN or W naming none
                     is refused. A plan that cannot be read is named
                     on stderr and listed as an item of kind unreadable,
                     whatever --kind, --since and --before keep, unless
                     --plan, --workstream or --repo leaves it out. Exits 0
                     with unreadable plans listed, and nonzero only when
                     the listing itself fails: a refused flag, PLAN or W,
                     an argument open takes none of (exit 2), a plans
                     directory it cannot read, or workstream
                     titles it cannot read, after printing the items
  pickup PLAN [--session HARNESS:ID]
                     pick PLAN up in a fresh session, as the line carry
                     prints says: add this session (from the environment,
                     or --session) to its SESSIONS once, set it working,
                     and print the skills it works under, its open
                     follow-ups and its brief. Refused for a plan whose
                     work was carried on, naming the plan that holds it.
                     It pulls the plans first. A plan of this host that
                     another host claimed is first settled to that claim,
                     as sync does, so it is refused naming the claiming
                     plan; work logged in PLAN since the claim becomes a
                     question in PLAN first. Another host's plan is
                     claimed: its open work goes to a plan of this host
                     carried from it, made the first time, with the
                     worktree pickup runs in, which is picked up; that
                     host settles its plan to it. It names each branch
                     origin lacks, or says it could not check
  withdraw PLAN      withdraw the claim of PLAN, a plan of this host that
                     pickup took another host's plan's work into: log a
                     withdrawn event on it, keeping its CARRIED_FROM, so
                     the other host settles nothing to it; a later pickup
                     claims again. Refused once the other host settled
                     its plan to PLAN: picking PLAN up there moves the
                     work back. It pulls the plans first
  brief PLAN         what an agent needs to go on after a compaction: the goal,
                     the decisions, the steps and parts ready, the questions
                     the operator can answer now, the steps done but not
                     verified, the open follow-ups, and any structure drift;
                     Codex's hook adds it after one
  brief PLAN --resume
                     what a session needs to go on after /clear or a
                     compaction, within 10,000 bytes: the goal, the open
                     questions, the steps under way and ready, what waits on
                     what, branches and pull requests, any structure drift,
                     the decisions since
                     the last hand-back or sign-pass, and the IDs and
                     commands for the rest; Claude Code's SessionStart hook
                     adds it after either
  decisions PLAN [--all] [--json]
                     the questions settled as DECIDED, with their answers;
                     --all adds the parts'
  brags              as JSON, the brag items the operator approved, of every
                     host's plans and their parts, that no brag file holds
                     yet (an entry whose PLAN and QUESTION name it), each
                     with its plan file, ID, title, summary and the
                     PULL_REQUESTS of the file that holds it: those brag
                     writes once their change has merged
  ask PLAN --question TEXT --recommendation TEXT [--priority A|B|C]
      [--context TEXT | --text-file F] [--alternative TEXT]... [--after ID]...
      [--part P1] [--kind QKIND]
                     write a question for the operator under Questions, in
                     the plan's file or the part's, as its next question ID,
                     in the form questions reads, and log it as asked; a
                     kind is kept as its KIND property, which questions
                     --json shows as kind
  ask PLAN ... --answer TEXT [--role R]
                     write a reversible decision of your own, settled as
                     written, and log it as asked and decided
  decide PLAN QID --answer TEXT [--drop | --supersedes QID] [--role R]
                     settle open question QID in place with the operator's
                     answer, or with --drop as dropped, why in --answer;
                     --supersedes marks the settled question it replaces
                     SUPERSEDED; log it as decided
  decide --drop --text-file F [--role R]
                     drop the question each line of F names, a line being
                     PLAN QID REASON: PLAN a file or a name of this host's
                     plan, REASON the rest of the line; blank lines are
                     skipped. Every line is checked first, and one naming
                     no open question, or one twice, refuses them all
  followup PLAN --title T --found-in ID [--context T | --text-file F] [--part P1]
                     record work found while doing item ID, outside its
                     scope, as a TODO under Follow-ups with the next follow-up
                     ID, and log it as discovered; its keyword then follows
                     its log, as a step's does
  step PLAN --title T [--text TEXT | --text-file F] [--after ID]... [--part P1]
                     add a step at the end of Steps, in the plan's file or
                     the part's, as its next step ID, and log it as planned
  part PLAN --title T [--text TEXT | --text-file F] [--after ID]... [--repo R]
      [--branch BASE..BRANCH] [--worktree DIR]
                     add a part at the end of Distribution as the next part
                     ID, its text starting "R: BRANCH on BASE, worktree
                     DIR." when given them, and log it as planned
  edit PLAN ID [--title T] [--text TEXT | --text-file F]
                     change the title or the text of step, part or
                     follow-up ID in place, keeping its keyword, tags,
                     drawers and the headings under it; an empty --text
                     removes the text. Log it as planned
  edit PLAN QID --kind retro
                     mark question QID, open or settled, that has no QKIND
                     as a retro proposal, as ask --kind retro would have;
                     log it as planned
  after PLAN ID ID... | after PLAN ID --clear
                     set the AFTER of step, part or question ID to the IDs
                     it waits for, or with --clear none; log it as planned
  section PLAN Goal|Verification (--text TEXT | --text-file F) [--part P1]
                     write the whole of the plan's, or the part's, Goal or
                     Verification, the sections that hold text; log it as
                     planned
                     TEXT may hold line breaks, but no line Org reads as a
                     heading, a drawer, a planning line or a #+ keyword
                     other than a block's. A Goal holds a line starting
                     "Builds on:", one starting "Qualities:" and one
                     starting "Likely next changes:", each followed by
                     text, as the plan-work skill says
  visual PLAN --branch B --range BASE..TIP --diagram ID [--caption C]
  visual PLAN --branch B (--tape FILE | --url URL) --caption C
  visual PLAN VID --url URL
                     keep a visual of branch B in the plan's own Visuals,
                     the section added with its first entry, and log it as
                     planned: diagram ID of the review record of
                     BASE..TIP, resolved in the worktree agent-plan runs
                     in, with its Mermaid, verdict and range, refused
                     unless its verdict is holds or corrected; a VHS tape's
                     source, refused for a line Org reads as structure, as
                     section's text is, or any #+ line; or a screenshot's
                     or recording's https GitHub attachment URL. The caption
                     is the entry's title, a diagram's own by default.
                     The same visual again (a diagram by B, ID and range, a
                     tape by B and source, a URL by B and URL) replaces its
                     entry, keeping its caption unless one is given, and
                     writes nothing where that changes nothing. VID --url
                     gives entry VID its recording's URL
  digest --date YYYY-MM-DD (--text TEXT | --text-file F)
                     write TEXT as the demo digest named for that day, the
                     last of the range it covers, at
                     digests/YYYY/MM-DD-demo.org in the notes repository,
                     replacing the one there. Refused over 64 KiB, and for
                     text without a level-1 heading per change whose
                     property drawer holds PLAN, an id: link, and PR,
                     OWNER/NAME#N or its GitHub URL. The same text again
                     writes nothing
  brag PLAN QID --pr OWNER/NAME#N --date YYYY-MM-DD
                     add the merged change's entry to brag/YYYY.org in the
                     notes repository, YYYY the year of --date, the day it
                     merged, from brag item QID of PLAN or its parts, a
                     question of kind brag: its title as the heading, with
                     PR, REPOSITORY, PLAN, an id: link to PLAN, and
                     QUESTION, QID, and its answer, the summary the
                     operator approved. Refused unless the operator
                     approved QID (DECIDED by decide, not ask --answer,
                     which a brag item refuses). An entry for the same pull
                     request again writes nothing, and is refused where it
                     differs.
                     Any host writes them, and its sync sends them; a
                     digest or brag file changed on two hosts at once
                     leaves sync behind origin, saying so, rather than
                     send either over the other
  reference PLAN URL [--note TEXT]
                     keep URL under References, or set its note: what it was
                     used for and which decisions (Q IDs) it fed; log it as
                     referenced. remind adds every URL of the operator's
                     own prompts this way, with no note
  link PLAN OTHER --why TEXT
                     write "- [[id:ID][TITLE]]: TEXT" under Related in PLAN, ID
                     and TITLE being OTHER's file-level ID and title, and log
                     it as linked; nothing when PLAN already links OTHER.
                     Refused for PLAN itself, a part's file, and a plan in
                     the old form, which has no file-level ID
  carry PLAN [--title T] [--slug S] [--text GOAL] [--template NAME]
                     move what PLAN leaves open, its unsettled steps, open
                     follow-ups and open questions, under the same IDs to
                     the plan it is carried to, made the first time with
                     PLAN's title, slug, goal, repositories, branches,
                     worktrees, harness, pull requests, skills and pipeline
                     unless given, and with --template, while it has no
                     steps, the review stages of template NAME (the steps
                     it marks :STAGE: review) under fresh IDs, waiting on
                     the carried steps; CARRIED_TO and CARRIED_FROM name each
                     other, and the new plan links PLAN under Related. Each
                     step and follow-up becomes CARRIED in PLAN and each
                     question DROPPED; PLAN then takes no new work. Run
                     again, it finishes a run that stopped and otherwise
                     changes nothing. Refused while a part's steps are open,
                     for a plan with nothing open, for another host's
                     plan, whose work pickup takes to this host, and,
                     once it has settled PLAN to it, for a plan another
                     host's pickup claimed
  related PLAN [--json]
                     the plans, any host's, related to PLAN, and why, as
                     "- hard|soft [linked] NAME (TITLE): EVIDENCE"; writes
                     nothing. Hard evidence, which links PLAN to the other
                     by itself (as link does, the evidence as TEXT) when
                     new, set, step, part, edit, section or the commit hook
                     gives PLAN some: a branch both work on or one stacks
                     on, a pull request both name, a part or follow-up of
                     one that the other's text names on a line with the
                     plan's name, a commit both logs record on one branch.
                     Softer signs, for an agent to judge and link: a session
                     or linked worktree both name, one's text naming the
                     other. main, master and the main checkout are no
                     evidence. A plan that cannot be read is named on
                     stderr, and the exit is 1, after the rest
  postpone PLAN ID (--until 'YYYY-MM-DD[ HH:MM]' | --clear)
                     schedule step or part ID for that day or time, which
                     keeps it out of the ready lists and the agenda until
                     then, or clear its schedule; log it as postponed
  statusline         Claude Code's status line and Emacs's mode line (reads
                     stdin): the session's context and quota windows from
                     Claude Code's input, then the open questions of the
                     session's plan, else of the plan of the worktree "cwd"
                     is in; or nothing. Never touches the network. Ends with
                     "checkpoint · /clear" where that plan stands at a
                     checkpoint (a hand-back, a sign-pass handed over or
                     signed, or a decision that left no question to ask) and
                     the context holds 200K tokens or more or its cache has
                     gone cold. Records the quota windows in
                     $XDG_STATE_HOME/agent-plan/usage.json for quota-stop,
                     an equal or higher reading of a window replacing a
                     lower one until the window resets
  quota-stop --threshold N
                     Claude Code's PreToolUse hook (reads stdin): while a
                     window statusline recorded is at or above N percent,
                     its reset ahead and seen in the last 5 minutes, denies
                     every call but Read, Grep, Glob, ToolSearch, Skill,
                     AskUserQuestion, TaskStop, SubagentHandback, agent_ops'
                     agent_plan tools, agent-plan alone on a Bash line,
                     and a ScheduleWakeup, or a
                     CronCreate pinned to one minute ("M H DoM Mon *"),
                     that fires after the reset, naming the window, its
                     share and its reset (the window that resets last, with
                     both over), and the call that schedules the main
                     session's resume just after it; with no record it can
                     read, denies nothing
  quota-stop --harness codex --threshold N
                     the same as Codex's PreToolUse hook, from the windows
                     codex-usage recorded: denies every call but
                     update_plan, request_user_input, wait_agent,
                     close_agent, agent_ops' agent_plan tools and
                     agent-plan alone on a Bash line, and
                     tells the session to end its turn for the operator to
                     resume, Codex having no tool to schedule that; exits 2
                     where Claude Code's exits 1
  codex-usage       read the Codex account's quota windows through
                     ` + "`codex app-server`" + ` (account/rateLimits/read) and
                     record them in $XDG_STATE_HOME/agent-plan/codex-usage.json,
                     as statusline records Claude's; needs Codex's login and
                     the network, so a timer runs it, never a session
  own PLAN --worktree DIR --agent ID
                     record agent ID, the harness's ID for a sub-agent or
                     "main" for the session's main thread, as the one agent
                     that edits files in the worktree DIR (OWNERS in the plan)
  remind [--harness claude|codex]
                     a hook (reads stdin; Codex's passes --harness codex,
                     which says whose transcript it names) that asks, in a
                     session with a plan,
                     for the coordinator to check a finished sub-agent's report
                     and log its part (Claude Code's UserPromptSubmit and
                     PostToolUse on Agent, Codex's PostToolUse on
                     wait_agent), and for a compaction to keep what the plan
                     lacks (Claude Code's PreCompact) or the plan to be
                     brought up to date after one (Codex's SessionStart);
                     keeps the URLs of the operator's own prompts as
                     references (Claude Code's and Codex's
                     UserPromptSubmit); and on those prompts,
                     task-notifications included, adds a line for each result
                     of the session's sign-passes not yet delivered, logging
                     it as sign-delivered, marked stale when over a day old;
                     and on every one of those prompts, with or without a
                     plan, adds the time and how long since the operator's
                     previous message in the session; files each line the
                     operator ran with ! that exited non-zero since the
                     agent last spoke as a retro question, once (Codex's
                     UserPromptSubmit); and on a Claude Code Stop of the main
                     thread in zellij, marks the pane while the plan has
                     questions the operator can answer; blocks nothing
  sign-id [--plan PLAN] [--session ID] [--branch B]... [--worktree DIR] [--base REF]
                     log a sign-pass about to be handed to the operator as
                     sign-requested in the plan of this session (--session,
                     else CLAUDE_CODE_SESSION_ID or CODEX_THREAD_ID) and
                     worktree, and print its ID for
                     ` + "`git sign-pass --notify ID`" + `; refused without a plan.
                     --plan selects an own-host plan file or name under the
                     configured plans directory instead of automatic lookup.
                     The event's WORKTREE is where git sign-pass runs (the
                     worktree given, else the one sign-id runs in), and its
                     BASE the pass's --base, left out for main (or
                     origin/main); BRANCH defaults to the branch of that
                     worktree
  sign-result ID [--check] [--wait [--timeout DURATION]]
                     print each result of sign-pass ID and log those not yet
                     delivered as delivered, as remind does; exit 1 while it
                     has none. --check prints nothing and only exits 0 once
                     one is logged. --wait first waits for one, for at most
                     --timeout (default 24h), and exits 1 if none comes:
                     a session's waiter, run in the background
  init               clone the plans' repository where it is missing and
                     "plans.remote" names it, and point its origin at
                     "plans.remote"; then make the plans directory, with a
                     .gitignore for the lock files, as new does
  sync [--pull] [--settle DURATION]
                     take the other hosts' plans by fast-forwarding the
                     checked-out branch; then, if HEAD holds the remote's
                     branch, settle the claims other hosts' pickups made on
                     this host's plans, as a carry would, and commit this
                     host's plan files and workstreams
                     and nothing else
                     onto it, authored by the git user.name and user.email
                     (agent-plan sync <agent-plan@HOST.invalid> where there
                     is no user.email) and committed by agent-plan sync
                     <agent-plan@HOST.invalid>, and push that commit; --pull only takes them. It never
                     rebases or commits on the checked-out branch, and leaves
                     it where it is when it cannot fast-forward, unless the
                     remote is ahead only by this host's plan files, with
                     nothing staged: then it moves the branch and the index
                     to the remote's and keeps the working tree. The watcher
                     runs it, never an agent
  reseal PLAN        accept a log edited outside agent-plan, recording that in
                     it; the operator's to run

find, status, new and workstream first take the other hosts' plans, quietly,
if they can.

Values are single lines but --text and --context, which may span lines as
section says; list values hold no whitespace. --text-file FILE gives --text,
ask's and followup's --context, or decide --drop its lines, the text of FILE,
a regular file in the caller's worktree or the scratch area ($TMPDIR, /tmp)
and not a credential.
KIND: ` + strings.Join(plans.Kinds, ", ") + `
QKIND: ` + strings.Join(plans.QuestionKinds, ", ") + `
OKIND: ` + strings.Join(plans.OpenKinds, ", ") + `
ROLE: ` + strings.Join(plans.Roles, ", ") + `
OUTCOME: ` + strings.Join(plans.Outcomes, ", ") + `
`

// scratchRoots are the directories outside the caller's worktree that
// --text-file may name a file in.
var scratchRoots = guard.ScratchRoots

// readTextFile is the text in the file path, which flag (--text-file,
// --events-file or --tape) names. agent-plan runs outside Claude Code's
// sandbox and plans are pushed to the plans' remote, so the file must be
// in the caller's worktree or a scratch root, and not a credential, as
// checkedfile.Read checks.
func readTextFile(ctx context.Context, flag, path string) (string, error) {
	roots := scratchRoots(ctx)
	if top, _ := checkout(ctx); top != "" {
		roots = append(roots, top)
	}
	data, err := checkedfile.Read(ctx, path, roots)
	write := "write it to a file of its own under $TMPDIR, and pass that as `" + flag + " FILE`"
	switch {
	case errors.Is(err, checkedfile.ErrLinked):
		return "", refusal.New("%s has other hard links, which may be anywhere, so where it is cannot be told from its name; %s", path, write)
	case errors.Is(err, checkedfile.ErrCredential):
		return "", refusal.New("%s is a credential, which stays out of plans; %s", path, write)
	case errors.Is(err, checkedfile.ErrOutside):
		return "", refusal.New("%s is outside the worktree agent-plan runs in, if any, and the scratch area ($TMPDIR, /tmp), and plans are pushed to "+
			"the plans' remote; %s", path, write)
	}
	return string(data), err
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	os.Exit(Main(env.With(context.Background(), env.Process()), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// Main runs agent-plan with args, in the Env of ctx, and returns its exit
// code.
func Main(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	e := env.From(ctx)
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if cli.IsHelp(args[0]) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) == 2 && (args[1] == "-h" || args[1] == "--help") {
		// Here, not in parse, for the commands below that take no flags.
		fmt.Fprint(stdout, commandUsage(args[0]))
		return 0
	}
	if args[0] == "quota-stop" {
		// Before plans.Load: it runs before every tool call.
		return quotaStop(e, args[1:], stdin, stdout, stderr)
	}
	if args[0] == "codex-usage" {
		return codexUsage(ctx, args[1:], stderr)
	}
	if args[0] == "statusline" {
		return statusLine(ctx, stdin, stdout)
	}
	if args[0] == "remind" {
		harness := "claude"
		if len(args) == 3 && args[1] == "--harness" && (args[2] == "claude" || args[2] == "codex") {
			harness = args[2]
		} else if len(args) != 1 {
			// Not 2, which a hook takes as blocking the event.
			fmt.Fprintln(stderr, "agent-plan: usage: agent-plan remind [--harness claude|codex]")
			return 1
		}
		// A failure asks for nothing, quietly.
		input := readAll(stdin)
		var out []byte
		if c, err := plans.Load(e); err == nil {
			out = c.Remind(ctx, input, harness)
		}
		if line := prompttime.Remind(prompttime.DefaultDir(e), input, time.Now()); line != "" {
			out = plans.WithContext(out, input, line)
		}
		if len(out) > 0 {
			stdout.Write(append(out, '\n'))
		}
		return 0
	}
	return run(ctx, args[0], args[1:], stdin, stdout, stderr)
}

// commandUsage is command's entries of usage, each a line indented by two
// spaces that starts with command and the lines indented further under it,
// then the notes after the last entry that apply: a paragraph naming
// command or, where the entries take --text or --context, --text, and each
// list line such as "OKIND: ..." whose name the entries hold. A command
// with no entry gets all of usage. command may name a subcommand, as
// "workstream list" does: its entries are that subcommand's, and the notes
// those naming the command.
func commandUsage(command string) string {
	lines := strings.Split(usage, "\n")
	entry := regexp.MustCompile(`^  ` + regexp.QuoteMeta(command) + `( |$)`)
	var picked []string
	in, last := false, 0
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "   "):
			last = i
		case strings.HasPrefix(line, "  "):
			in, last = entry.MatchString(line), i
		default:
			in = false
		}
		if in {
			picked = append(picked, line)
		}
	}
	if len(picked) == 0 {
		return usage
	}
	entries := strings.Join(picked, "\n")
	names := regexp.MustCompile(`\b[A-Z]+\b`).FindAllString(entries, -1)
	takesText := strings.Contains(entries, "--text") || strings.Contains(entries, "--context")
	named := regexp.MustCompile(`\b` + regexp.QuoteMeta(strings.Fields(command)[0]) + `\b`)
	list := regexp.MustCompile(`^([A-Z]+): `)
	out := []string{entries}
	var paragraph, lists []string
	flush := func() {
		text := strings.Join(paragraph, "\n")
		if text != "" && (named.MatchString(text) || takesText && strings.Contains(text, "--text")) {
			out = append(out, "", text)
		}
		paragraph = nil
	}
	for _, line := range lines[last+1:] {
		m := list.FindStringSubmatch(line)
		switch {
		case line == "":
			flush()
		case m == nil:
			paragraph = append(paragraph, line)
		default:
			flush()
			if slices.Contains(names, m[1]) {
				lists = append(lists, line)
			}
		}
	}
	flush()
	if len(lists) > 0 {
		out = append(append(out, ""), lists...)
	}
	return strings.Join(out, "\n") + "\n"
}

// parse parses flags wherever they fall among the positional arguments,
// which it returns, printing command's usage for --help or a bad flag:
// workstream's subcommand's alone, where its first positional argument
// names one.
func parse(command string, flags *flag.FlagSet, args []string, stdout, stderr io.Writer) ([]string, int, bool) {
	if sub := firstPositional(flags, args); command == "workstream" && (sub == "new" || sub == "list") {
		command += " " + sub
	}
	var positional []string
	for {
		if code, ok := cli.Parse(flags, args, commandUsage(command), stdout, stderr); !ok {
			return nil, code, false
		}
		rest := flags.Args()
		if len(rest) == 0 {
			return positional, 0, true
		}
		positional, args = append(positional, rest[0]), rest[1:]
	}
}

// firstPositional is the first of args that is neither a flag of flags
// nor the value a flag before it takes, or "".
func firstPositional(flags *flag.FlagSet, args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case arg == "-" || !strings.HasPrefix(arg, "-"):
			return arg
		}
		name := strings.TrimLeft(arg, "-")
		f := flags.Lookup(name)
		if strings.Contains(name, "=") || f == nil {
			continue
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
			i++
		}
	}
	return ""
}

// checkout is the top level and branch of the worktree the directory of
// ctx's Env is in.
func checkout(ctx context.Context) (top, branch string) {
	cwd := env.From(ctx).Dir()
	if cwd == "" {
		return "", ""
	}
	return checkoutAt(ctx, cwd)
}

// checkoutAt is the top level and branch of the worktree dir is in.
func checkoutAt(ctx context.Context, dir string) (top, branch string) {
	top, err := git.In(ctx).Run("-C", dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", ""
	}
	branch, _ = git.In(ctx).Run("-C", dir, "branch", "--show-current")
	return top, branch
}

func run(ctx context.Context, command string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	var (
		title    = flags.String("title", "", "")
		slug     = flags.String("slug", "", "")
		harness  = flags.String("harness", "", "")
		template = flags.String("template", "", "")
		parent   = flags.String("parent", "", "")
		part     = flags.String("part", "", "")
		item     = flags.String("item", "", "")
		kind     = flags.String("kind", "", "")
		summary  = flags.String("summary", "", "")
		role     = flags.String("role", "", "")
		agent    = flags.String("agent", "", "")
		commit   = flags.String("commit", "", "")
		revision = flags.String("revision", "", "")
		evidence = flags.String("evidence", "", "")
		review   = flags.String("review", "", "")
		outcome  = flags.String("outcome", "", "")
		reopens  = flags.String("reopens", "", "")
		format   = flags.String("format", "org", "")
		hook     = flags.Bool("hook", false, "")
		chosen   = flags.Bool("chosen", false, "")
		pull     = flags.Bool("pull", false, "")
		all      = flags.Bool("all", false, "")
		asJSON   = flags.Bool("json", false, "")
		count    = flags.Bool("count", false, "")
		waiting  = flags.Bool("waiting", false, "")
		answer   = flags.String("answer", "", "")
		settle   = flags.Duration("settle", 0, "")
		question = flags.String("question", "", "")
		context  = flags.String("context", "", "")
		advice   = flags.String("recommendation", "", "")
		priority = flags.String("priority", "", "")
		drop     = flags.Bool("drop", false, "")
		replaces = flags.String("supersedes", "", "")
		until    = flags.String("until", "", "")
		since    = flags.String("since", "", "")
		before   = flags.String("before", "", "")
		foundIn  = flags.String("found-in", "", "")
		note     = flags.String("note", "", "")
		why      = flags.String("why", "", "")
		unset    = flags.Bool("clear", false, "")
		check    = flags.Bool("check", false, "")
		wait     = flags.Bool("wait", false, "")
		timeout  = flags.Duration("timeout", 24*time.Hour, "")
		resume   = flags.Bool("resume", false, "")
		text     = flags.String("text", "", "")
		textFile = flags.String("text-file", "", "")
		run      = flags.String("command", "", "")
		runDir   = flags.String("dir", "", "")
		signBase = flags.String("base", "", "")
		reason   = flags.String("reason", "", "")
		span     = flags.String("range", "", "")
		drawing  = flags.String("diagram", "", "")
		caption  = flags.String("caption", "", "")
		tape     = flags.String("tape", "", "")
		address  = flags.String("url", "", "")
		date     = flags.String("date", "", "")
		pr       = flags.String("pr", "", "")
		// Repeatable for new; log and find take one each.
		repos    multi
		branches multi
		trees    multi
		sessions multi
		// Repeatable for ask.
		alternatives multi
		after        multi
		// Repeatable for open; sign-id and new take the last.
		planArgs multi
		streams  multi
	)
	flags.Var(&alternatives, "alternative", "")
	flags.Var(&after, "after", "")
	flags.Var(&planArgs, "plan", "")
	flags.Var(&streams, "workstream", "")
	flags.Var(&repos, "repo", "")
	flags.Var(&branches, "branch", "")
	flags.Var(&trees, "worktree", "")
	flags.Var(&sessions, "session", "")
	// batch is nil unless --events-file is given, even as "".
	var batch *string
	flags.Func("events-file", "", func(file string) error { batch = &file; return nil })
	positional, code, ok := parse(command, flags, args, stdout, stderr)
	if !ok {
		return code
	}
	signPlan, stream := lastValue(planArgs), lastValue(streams)
	given, ok := commandFlags(command, flags, *unset, signPlan, stderr)
	if !ok {
		return 2
	}
	if given["text-file"] && command != "decide" {
		if code := commandText(ctx, command, *textFile, text, context, given, stdout, stderr); code != 0 {
			return code
		}
	}
	if (command != "new" && (len(trees) > 1 || len(sessions) > 1)) || (command != "new" && command != "sign-id" && len(branches) > 1) {
		fmt.Fprintf(stderr, "agent-plan %s: --branch, --worktree and --session are given once\n", command)
		return 2
	}
	branch, session, worktree := lastValue(branches), lastValue(sessions), lastValue(trees)
	report := func(result any, err error) int {
		return cli.Report("agent-plan", result, err, 0, stdout, stderr)
	}
	e := env.From(ctx)
	c, err := plans.Load(e)
	if err != nil {
		return report(nil, err)
	}
	// reportLinking reports a command that may have given p new evidence
	// of related plans, then links p to them, saying so on stderr.
	reportLinking := func(p plans.Plan) func(any, error) int {
		return func(result any, err error) int {
			return reportLinked(ctx, c, p, result, err, report, stderr)
		}
	}
	wantPlan := func() (plans.Plan, bool) {
		if len(positional) != 1 {
			fmt.Fprintf(stderr, "agent-plan %s: takes one PLAN\n", command)
			return plans.Plan{}, false
		}
		p, err := c.Open(positional[0])
		if err != nil {
			report(nil, err)
			return plans.Plan{}, false
		}
		return p, true
	}
	if command == "new" || command == "status" || command == "workstream" || (command == "find" && !*hook) {
		c.Pull(ctx)
	}
	switch command {
	case "workstream":
		return runWorkstream(ctx, *title, *summary, *asJSON, c, positional, stdout, stderr, report)
	case "new":
		return runNew(ctx, plans.NewOptions{Title: *title, Slug: *slug, Repos: repos, Branches: branches, Worktrees: trees,
			Sessions: sessions, Harness: *harness, Parent: *parent, Part: *part, Template: *template, Workstream: stream}, c, positional, stderr, report)
	case "log":
		return runLog(ctx, plans.Event{Kind: *kind, Item: *item, Summary: *summary, Role: *role, Agent: *agent,
			Branch: branch, Commit: *commit, Evidence: *evidence, Review: *review, Outcome: *outcome, Reopens: *reopens,
			Command: *run, Dir: *runDir}, *revision, batch, report, wantPlan)
	case "commits":
		return runCommits(e, *item, *revision, repos, c, positional, report)
	case "resolve-commit":
		return runResolveCommit(*revision, repos, c, positional, report)
	case "waiting":
		return runWaiting(*asJSON, stdout, report, wantPlan)
	case "audit":
		return runAudit(ctx, *asJSON, c, positional, stdout, stderr, report)
	case "acknowledge":
		return runAcknowledge(*evidence, c, positional, stderr, report)
	case "find":
		return runFind(ctx, *harness, *hook, *chosen, plans.FindOptions{Session: session, Worktree: worktree, Branch: branch}, c, stdin, stdout, stderr, report)
	case "worktrees":
		return runWorktrees(session, c, positional, given, stdout, stderr, report)
	case "goal":
		return runGoal(*part, stdout, report, wantPlan)
	case "status":
		return runStatus(*format, stdout, report, wantPlan)
	case "questions":
		return runQuestions(*kind, *all, *asJSON, *count, *waiting, stdout, report, wantPlan)
	case "open":
		return runOpen(plans.OpenFilter{Kind: *kind, Plans: planArgs, Workstreams: streams, Repos: repos}, *since, *before, *asJSON, c, positional, stdout, stderr, report)
	case "pickup":
		return runPickup(ctx, lastValue(sessions), c, positional, stdout, stderr, report)
	case "withdraw":
		return runWithdraw(ctx, c, positional, stdout, stderr, report)
	case "brief":
		return runBrief(*resume, stdout, report, wantPlan)
	case "decisions":
		return runDecisions(*all, *asJSON, stdout, report, wantPlan)
	case "ask":
		return runAsk(plans.AskOptions{Part: *part, Question: *question, Priority: *priority, Context: *context,
			Recommendation: *advice, Answer: *answer, Role: *role, Kind: *kind, Alternatives: alternatives, After: after}, report, wantPlan)
	case "decide":
		return runDecide(ctx, plans.DecideOptions{Answer: *answer, Drop: *drop, Supersedes: *replaces,
			Role: *role}, *textFile, given, c, positional, stderr, report)
	case "followup":
		return runFollowup(plans.FollowupOptions{Title: *title, FoundIn: *foundIn, Context: *context, Part: *part}, report, wantPlan)
	case "step", "part":
		return runStep(command, plans.EntryOptions{Section: "Steps", Part: *part, Title: *title, Text: *text, After: after,
			Repo: lastValue(repos), Branch: branch, Worktree: worktree}, len(repos), len(repos)+len(branches)+len(trees), stderr, wantPlan, reportLinking)
	case "edit":
		return runEdit(title, text, *kind, c, positional, given, stderr, report, reportLinking)
	case "after":
		return runAfter(*unset, c, positional, stderr, report)
	case "section":
		return runSection(*part, *text, c, positional, given, stderr, report, reportLinking)
	case "visual":
		return runVisual(ctx, plans.VisualOptions{Branch: branch, Caption: *caption, URL: *address}, *span, *drawing, *tape, c, positional, stderr, report)
	case "brags":
		return runBrags(c, positional, stderr, report)
	case "digest", "brag":
		return runNotes(command, *date, *pr, *text, c, positional, given, stderr, report)
	case "reference":
		return runReference(*note, c, positional, stderr, report)
	case "link":
		return runLink(*why, c, positional, stderr, report)
	case "carry":
		return runCarry(ctx, plans.CarryOptions{Title: *title, Slug: *slug, Goal: *text, Template: *template}, c, positional, stderr, report)
	case "postpone":
		return runPostpone(*until, *unset, c, positional, stderr, report)
	case "init":
		return runInit(ctx, c, stderr, report)
	case "sync":
		return runSync(ctx, *pull, *settle, c, positional, stderr, report)
	case "own":
		return runOwn(*agent, worktree, report, wantPlan)
	case "set":
		return runSet(*part, c, positional, stderr, report, reportLinking)
	case "related":
		return runRelated(ctx, *asJSON, c, stdout, stderr, report, wantPlan)
	case "unfile":
		return runUnfile(*part, *reason, c, positional, stderr, report)
	case "reseal":
		return runReseal(report, wantPlan)
	case "sign-id":
		return runSignID(ctx, plans.SignRequest{Plan: signPlan, Session: session, Worktree: worktree, Branches: branches, Base: *signBase}, c, positional, stdout, stderr, report)
	case "sign-result":
		return runSignResult(*check, *wait, *timeout, c, positional, stdout, stderr, report)
	}
	fmt.Fprint(stderr, usage)
	return 2
}

// signPoll is how often sign-result --wait reads the log for a result.
const signPoll = time.Second

func readAll(r io.Reader) []byte {
	data, _ := io.ReadAll(r)
	return data
}

// hookReport writes a hook's output; a failure reaches the operator on stderr
// without blocking the session.
func hookReport(out []byte, err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "agent-plan: %s\n", err)
		return 1
	}
	if len(out) > 0 {
		stdout.Write(append(out, '\n'))
	}
	return 0
}

func statusLine(ctx context.Context, stdin io.Reader, stdout io.Writer) int {
	// Claude Code shows whatever this prints, so a failure prints
	// nothing.
	input := readAll(stdin)
	if ws, ok := quota.FromClaudeStatus(input, time.Now()); ok {
		_ = quota.Record(quota.File(env.From(ctx)), ws) // a reading not recorded waits for the next refresh
	}
	var parts []string
	if line := quota.StatusLine(input, time.Now()); line != "" {
		parts = append(parts, line)
	}
	if c, err := plans.Load(env.From(ctx)); err == nil {
		if line := c.StatusLine(ctx, input); line != "" {
			parts = append(parts, line)
		}
		if checkpointHint(ctx, c, input, time.Now()) != "" {
			parts = append(parts, "checkpoint · /clear")
		}
	}
	if len(parts) > 0 {
		fmt.Fprintln(stdout, strings.Join(parts, " · "))
	}
	return 0
}

func runWorkstream(ctx context.Context, title string, summary string, asJSON bool, c plans.Config, positional []string, stdout io.Writer, stderr io.Writer, report func(any, error) int) int {
	switch {
	case len(positional) == 1 && positional[0] == "new" && !asJSON:
		return report(c.NewWorkstream(ctx, title, summary))
	case len(positional) == 1 && positional[0] == "list" && title == "" && summary == "":
		ws, err := c.Workstreams()
		if err != nil || asJSON {
			return report(ws, err)
		}
		for _, w := range ws {
			fmt.Fprintf(stdout, "- %s (%s)\n", w.Title, w.Name)
		}
		return 0
	}
	fmt.Fprint(stderr, "agent-plan workstream: takes new --title T [--summary S], or list [--json]\n")
	return 2
}

func runNew(ctx context.Context, o plans.NewOptions, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 {
		fmt.Fprint(stderr, commandUsage("new"))
		return 2
	}

	if len(o.Sessions) == 0 {
		if h, id := plans.EnvSession(env.From(ctx)); id != "" {
			o.Sessions = []string{h + ":" + id}
			if o.Harness == "" {
				o.Harness = h
			}
		}
	}
	if len(o.Worktrees) == 0 {
		if top, _ := checkout(ctx); top != "" && !strings.ContainsAny(top, " \t") {
			o.Worktrees = []string{top}
		}
	}
	made, err := c.New(ctx, o, time.Now())
	if made.Note != "" {
		fmt.Fprintf(stderr, "agent-plan: %s\n", made.Note)
	}
	if made.Unlinked != "" {
		fmt.Fprintf(stderr, "agent-plan: linking related plans: %s\n", made.Unlinked)
	}
	return report(made, err)
}

func runLog(ctx context.Context, e plans.Event, revision string, batch *string, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	if batch != nil {
		return runLogBatch(ctx, *batch, report, wantPlan)
	}
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	e, err := withRevision(ctx, e, revision)
	if err != nil {
		return report(nil, err)
	}
	return report(p.Log(e, time.Now()))
}

// withRevision is e recording the exact commit revision names in the
// caller's worktree, as --revision gives it, or e as it is without one.
func withRevision(ctx context.Context, e plans.Event, revision string) (plans.Event, error) {
	if revision == "" {
		return e, nil
	}
	top, _ := checkout(ctx)
	identity, err := plans.CommitIdentity(ctx, top, revision)
	if err != nil {
		return e, err
	}
	e.Repository, e.Revision, e.Worktree = identity.Repository, identity.Revision, identity.Worktree
	if e.Commit != "" && e.Commit != identity.Commit {
		return e, fmt.Errorf("--commit does not match --revision's subject")
	}
	e.Commit = identity.Commit
	return e, nil
}

// eventFlags are log's flags for one event, which each line of
// --events-file gives in their place.
var eventFlags = []string{"item", "kind", "summary", "role", "agent", "branch", "commit", "revision", "evidence", "review",
	"outcome", "reopens", "command", "dir"}

// batchEvent is a line of --events-file: log's flags for one event, by
// name, but --command and --dir, which only a hand-back takes, and a
// hand-back is logged alone.
type batchEvent struct {
	Item     string `json:"item"`
	Kind     string `json:"kind"`
	Summary  string `json:"summary"`
	Role     string `json:"role"`
	Agent    string `json:"agent"`
	Branch   string `json:"branch"`
	Commit   string `json:"commit"`
	Revision string `json:"revision"`
	Evidence string `json:"evidence"`
	Review   string `json:"review"`
	Outcome  string `json:"outcome"`
	Reopens  string `json:"reopens"`
}

// runLogBatch logs each event a line of file holds, as log --events-file:
// all of them, or none and the refusal of the first line refused.
func runLogBatch(ctx context.Context, file string, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	text, err := readTextFile(ctx, "--events-file", file)
	if err != nil {
		return report(nil, err)
	}
	var events []plans.Event
	var lines []int
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		e, err := parseEvent(ctx, line)
		if err != nil {
			return report(nil, atLine(file, i+1, err))
		}
		events, lines = append(events, e), append(lines, i+1)
	}
	logged, err := p.LogBatch(events, time.Now())
	if b := (*plans.BatchError)(nil); errors.As(err, &b) {
		err = atLine(file, lines[b.Index], b.Err)
	}
	return report(logged, err)
}

// parseEvent is the event a line of --events-file gives.
func parseEvent(ctx context.Context, line string) (plans.Event, error) {
	d := json.NewDecoder(strings.NewReader(line))
	d.DisallowUnknownFields()
	var b batchEvent
	err := d.Decode(&b)
	if err == nil {
		if _, end := d.Token(); end != io.EOF {
			err = errors.New("more follows the object")
		}
	}
	if err != nil {
		return plans.Event{}, refusal.New("it is not one JSON object of log's flags (%v). Write each event on a line of its own, as "+
			"`{\"item\": \"S1\", \"kind\": \"done\", \"revision\": \"HEAD\"}`", err)
	}
	return withRevision(ctx, plans.Event{Kind: b.Kind, Item: b.Item, Summary: b.Summary, Role: b.Role, Agent: b.Agent,
		Branch: b.Branch, Commit: b.Commit, Evidence: b.Evidence, Review: b.Review, Outcome: b.Outcome, Reopens: b.Reopens}, b.Revision)
}

// atLine is err about line n of file, a refusal still if it was one.
func atLine(file string, n int, err error) error {
	var r refusal.Refusal
	if errors.As(err, &r) {
		return refusal.New("%s line %d: %s", file, n, r)
	}
	return fmt.Errorf("%s line %d: %w", file, n, err)
}

func runCommits(e env.Env, item string, revision string, repos multi, c plans.Config, positional []string, report func(any, error) int) int {
	if len(positional) > 1 || len(repos) > 1 {
		return report(nil, fmt.Errorf("commits takes at most one PLAN and --repo"))
	}
	plan := ""
	if len(positional) == 1 {
		plan = positional[0]
	}
	// Claude Code keeps a record of each session it runs here.
	live := ""
	if home := e.Get("HOME"); home != "" {
		live = filepath.Join(home, ".claude", "sessions")
	}
	return report(c.Commits(plans.CommitOptions{Plan: plan, Repository: lastValue(repos), Revision: revision, Item: item, LiveSessions: live}))
}

func runResolveCommit(revision string, repos multi, c plans.Config, positional []string, report func(any, error) int) int {
	if len(positional) != 0 || len(repos) > 1 {
		return report(nil, fmt.Errorf("resolve-commit takes --revision and at most one --repo, without PLAN"))
	}
	return report(c.ResolveCommit(lastValue(repos), revision))
}

func runAudit(ctx context.Context, asJSON bool, c plans.Config, positional []string, stdout, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "agent-plan audit: scans all plans; takes only --json")
		return 2
	}
	result, err := c.Audit(ctx)
	if err != nil || asJSON {
		return report(result, err)
	}
	for _, d := range result.Diagnostics {
		fmt.Fprintf(stdout, "%s %s %s: %s\n", d.Severity, d.Kind, d.Plan, d.Message)
	}
	return 0
}

func runAcknowledge(evidence string, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 2 {
		fmt.Fprintln(stderr, "agent-plan acknowledge: takes PLAN EVENT --evidence TEXT")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	result, err := p.Acknowledge(positional[1], evidence, time.Now())
	return report(result, err)
}

func runWaiting(asJSON bool, stdout io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	ws, err := p.Waiting()
	if err != nil || asJSON {
		return report(ws, err)
	}
	for _, w := range ws {
		line := "- " + w.Item + ": `" + w.Command + "`"
		if w.Dir != "" {
			line += " in " + w.Dir
		}
		if w.Summary != "" {
			line += " (" + w.Summary + ")"
		}
		fmt.Fprintln(stdout, line)
	}
	return 0
}

func runFind(ctx context.Context, harness string, hook, chosen bool, o plans.FindOptions, c plans.Config, stdin io.Reader, stdout io.Writer, stderr io.Writer, report func(any, error) int) int {
	if hook {
		h := harness
		if h == "" {
			h = "claude"
		}
		input := readAll(stdin)
		var event struct {
			Name string `json:"hook_event_name"`
		}
		if json.Unmarshal(input, &event) == nil && event.Name == "SessionEnd" && h == "claude" {
			return hookReport(nil, c.SessionEndHook(ctx, input, time.Now()), stdout, stderr)
		}
		out, err := c.SessionHook(ctx, input, h)
		return hookReport(out, err, stdout, stderr)
	}
	if o == (plans.FindOptions{}) {
		session := ""
		if h, id := plans.EnvSession(env.From(ctx)); id != "" {
			session = h + ":" + id
		}
		if o = plans.Here(ctx, session, env.From(ctx).Dir()); o == (plans.FindOptions{}) {
			return report([]plans.Found{}, nil)
		}
	}
	if chosen {
		return report(c.Chosen(ctx, o))
	}
	return report(c.Find(o))
}

func runWorktrees(session string, c plans.Config, positional []string, given map[string]bool, stdout io.Writer, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 || given["worktree"] || given["branch"] {
		fmt.Fprint(stderr, "agent-plan worktrees: takes --session HARNESS:ID alone\n")
		return 2
	}
	trees, err := c.SessionWorktrees(session)
	if err != nil {
		return report(nil, err)
	}
	for _, tree := range trees {
		fmt.Fprintln(stdout, tree)
	}
	return 0
}

func runGoal(part string, stdout io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	goal, err := p.Goal(part)
	if err != nil {
		return report(nil, err)
	}
	io.WriteString(stdout, goal)
	return 0
}

func runStatus(format string, stdout io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	s, err := p.Status()
	if err == nil {
		s = p.WithClaims(s)
	}
	if err != nil || format == "json" {
		return report(s, err)
	}
	io.WriteString(stdout, s.Org())
	return 0
}

func runQuestions(kind string, all bool, asJSON bool, count bool, waiting bool, stdout io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	qs, err := p.Questions(all)
	if err != nil {
		return report(nil, err)
	}
	if !waiting {
		qs = plans.Askable(qs)
	}
	if qs, err = plans.OfKind(qs, kind); err != nil {
		return report(nil, err)
	}
	switch {
	case err != nil || asJSON:
		return report(qs, err)
	case count:
		fmt.Fprintln(stdout, len(qs))
	default:
		io.WriteString(stdout, plans.QuestionsOrg(qs))
	}
	return 0
}

func runOpen(f plans.OpenFilter, since, before string, asJSON bool, c plans.Config, positional []string, stdout io.Writer, stderr io.Writer, report func(any, error) int) int {
	var err error
	if len(positional) != 0 {
		fmt.Fprint(stderr, "agent-plan open: takes [--plan PLAN]... [--workstream W]... [--repo R]... [--kind KIND] [--since TIME] [--before TIME] [--json], and no PLAN of its own\n")
		return 2
	}
	if since != "" {
		if f.Since, err = plans.ParseTime("--since", since, time.Local); err != nil {
			return report(nil, err)
		}
	}
	if before != "" {
		if f.Before, err = plans.ParseTime("--before", before, time.Local); err != nil {
			return report(nil, err)
		}
	}
	items, err := c.OpenItems(f, time.Now())
	if items == nil {
		return report(nil, err)
	}
	if asJSON {
		report(items, nil)
	} else {
		io.WriteString(stdout, plans.OpenItemsOrg(items))
	}
	for _, it := range items {
		if it.Kind == plans.Unreadable {
			fmt.Fprintf(stderr, "agent-plan: %s is listed as unreadable: %s\n", it.Plan, it.Title)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-plan: %s\n", err)
		return 1
	}
	return 0
}

// runPickup joins this session, or the one --session names, to a plan
// carried to it, or claims another host's plan into one of this host's,
// as plans.Config.Pickup says, and prints what the session starts from.
func runPickup(ctx context.Context, session string, c plans.Config, positional []string, stdout, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "agent-plan pickup: takes one PLAN")
		return 2
	}
	if session == "" {
		if h, id := plans.EnvSession(env.From(ctx)); id != "" {
			session = h + ":" + id
		}
	}
	top, _ := checkout(ctx)
	if strings.ContainsAny(top, " \t") {
		top = ""
	}
	c.Pull(ctx)
	out, err := c.Pickup(ctx, positional[0], plans.PickupOptions{Session: session, Worktree: top}, time.Now())
	io.WriteString(stdout, out)
	if err != nil {
		return report(nil, err)
	}
	return 0
}

// runWithdraw withdraws the claim of a plan a pickup took another host's
// plan's work into.
func runWithdraw(ctx context.Context, c plans.Config, positional []string, stdout, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 1 {
		fmt.Fprint(stderr, commandUsage("withdraw"))
		return 2
	}
	c.Pull(ctx)
	out, err := c.Withdraw(positional[0], time.Now())
	if err != nil {
		return report(nil, err)
	}
	fmt.Fprintln(stdout, out)
	return 0
}

func runBrief(resume bool, stdout io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	var brief string
	var err error
	if resume {
		brief, err = p.ResumeBrief(time.Now(), plans.ResumeLimit)
	} else {
		brief, err = p.Brief(time.Now())
	}
	if err != nil {
		return report(nil, err)
	}
	io.WriteString(stdout, brief)
	return 0
}

func runDecisions(all bool, asJSON bool, stdout io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	ds, err := p.Decisions(all)
	if err != nil || asJSON {
		return report(ds, err)
	}
	io.WriteString(stdout, plans.DecisionsOrg(ds))
	return 0
}

func runAsk(o plans.AskOptions, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	return report(p.Ask(o,
		time.Now()))
}

func runDecide(ctx context.Context, o plans.DecideOptions, textFile string, given map[string]bool, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if given["text-file"] {
		return runDropFile(ctx, textFile, o, given, c, positional, stderr, report)
	}
	if len(positional) != 2 {
		fmt.Fprint(stderr, "agent-plan decide: takes PLAN QID --answer TEXT\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	return report(p.Decide(positional[1], o, time.Now()))
}

// runDropFile drops each question the file names, a "PLAN QID REASON" a
// line, for decide --drop --text-file FILE. It reads o.Drop, not whether
// --drop was given, so --drop=false refuses rather than drops.
func runDropFile(ctx context.Context, file string, o plans.DecideOptions, given map[string]bool, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 || !o.Drop || given["answer"] || given["supersedes"] {
		fmt.Fprint(stderr, "agent-plan decide: --text-file takes --drop and no PLAN, QID, --answer or --supersedes: each line of the file is PLAN QID REASON\n")
		return 2
	}
	text, err := readTextFile(ctx, "--text-file", file)
	if err != nil {
		return report(nil, err)
	}
	decided, err := c.DropQuestions(text, o.Role, time.Now())
	if err != nil {
		// report prints nothing on an error, so name what is done already.
		for _, d := range decided {
			fmt.Fprintf(stderr, "agent-plan: %s of %s was dropped before the failure\n", d.Question, d.File)
		}
	}
	return report(decided, err)
}

func runFollowup(o plans.FollowupOptions, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	return report(p.Followup(o,
		time.Now()))
}

func runStep(command string, o plans.EntryOptions, repoCount, locationCount int, stderr io.Writer, wantPlan func() (plans.Plan, bool), reportLinking func(plans.Plan) func(any, error) int) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}

	if command == "part" {
		if o.Part != "" || repoCount > 1 {
			fmt.Fprint(stderr, "agent-plan part: takes PLAN --title T and one --repo, and no --part: a part's file has no Distribution\n")
			return 2
		}
		o.Section = "Distribution"
	} else if locationCount > 0 {
		fmt.Fprint(stderr, "agent-plan step: a step takes no --repo, --branch or --worktree; a part does\n")
		return 2
	}
	return reportLinking(p)(p.AddEntry(o, time.Now()))
}

func runEdit(title *string, text *string, kind string, c plans.Config, positional []string, given map[string]bool, stderr io.Writer, report func(any, error) int, reportLinking func(plans.Plan) func(any, error) int) int {
	if len(positional) != 2 {
		fmt.Fprint(stderr, "agent-plan edit: takes PLAN ID [--title T] [--text TEXT], or PLAN QID --kind retro\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	o := plans.EditOptions{Kind: kind}
	if given["title"] {
		o.Title = title
	}
	if given["text"] {
		o.Text = text
	}
	return reportLinking(p)(p.EditEntry(positional[1], o, time.Now()))
}

func runAfter(unset bool, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) < 2 || (len(positional) == 2) != unset {
		fmt.Fprint(stderr, "agent-plan after: takes PLAN ID ID..., or PLAN ID --clear\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	return report(p.SetAfter(positional[1], positional[2:], time.Now()))
}

func runSection(part string, text string, c plans.Config, positional []string, given map[string]bool, stderr io.Writer, report func(any, error) int, reportLinking func(plans.Plan) func(any, error) int) int {
	if len(positional) != 2 || !given["text"] {
		fmt.Fprint(stderr, "agent-plan section: takes PLAN Goal|Verification (--text TEXT | --text-file F) [--part P1]\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	return reportLinking(p)(p.SetSection(part, positional[1], text, time.Now()))
}

func runReference(note string, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 2 {
		fmt.Fprint(stderr, "agent-plan reference: takes PLAN URL [--note TEXT]\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	return report(p.Reference(positional[1], note, time.Now()))
}

func runLink(why string, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 2 {
		fmt.Fprint(stderr, "agent-plan link: takes PLAN OTHER --why TEXT\n")
		return 2
	}
	return report(c.Link(positional[0], positional[1], why, time.Now()))
}

func runCarry(ctx context.Context, o plans.CarryOptions, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 1 {
		fmt.Fprint(stderr, "agent-plan carry: takes PLAN [--title T] [--slug S] [--text GOAL] [--template NAME]\n")
		return 2
	}
	return report(c.Carry(ctx, positional[0], o, time.Now()))
}

func runPostpone(until string, unset bool, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 2 || (until == "") == !unset {
		fmt.Fprint(stderr, "agent-plan postpone: takes PLAN ID and --until TIME or --clear\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	return report(p.Postpone(positional[1], until, time.Now()))
}

func runInit(ctx context.Context, c plans.Config, stderr io.Writer, report func(any, error) int) int {
	r, err := c.Init(ctx)
	if r.Note != "" {
		fmt.Fprintf(stderr, "agent-plan: %s\n", r.Note)
	}
	return report(r, err)
}

func runSync(ctx context.Context, pull bool, settle time.Duration, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 {
		fmt.Fprint(stderr, commandUsage("sync"))
		return 2
	}
	return report(c.Sync(ctx, plans.SyncOptions{PullOnly: pull, Settle: settle}))
}

func runOwn(agent string, worktree string, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	return report(p.SetOwner(worktree, agent, time.Now()))
}

func runSet(part string, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int, reportLinking func(plans.Plan) func(any, error) int) int {
	if len(positional) < 2 {
		fmt.Fprint(stderr, "agent-plan set: takes PLAN NAME [VALUE...] [--part P1]\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	name, values := positional[1], positional[2:]
	if err := p.SetProperty(part, name, values, time.Now()); err != nil {
		return report(nil, err)
	}
	return reportLinking(p)(map[string]any{"property": name, "values": values}, nil)
}

func runRelated(ctx context.Context, asJSON bool, c plans.Config, stdout io.Writer, stderr io.Writer, report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	rs, err := c.Related(ctx, p.File())
	if asJSON {
		report(rs, nil)
	} else {
		for _, r := range rs {
			state := "soft"
			if r.Hard {
				state = "hard"
			}
			if r.Linked {
				state += " linked"
			}
			fmt.Fprintf(stdout, "- %s %s (%s): %s\n", state, r.Plan, r.Title, strings.Join(r.Evidence, " "))
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-plan: %s\n", err)
		return 1
	}
	return 0
}

func runUnfile(part string, reason string, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 3 {
		fmt.Fprint(stderr, "agent-plan unfile: takes PLAN NAME VALUE --reason TEXT [--part P1]\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	name, value := positional[1], positional[2]
	if err := p.RemoveFromProperty(part, name, value, reason, time.Now()); err != nil {
		return report(nil, err)
	}
	return report(map[string]any{"property": name, "removed": value, "reason": reason}, nil)
}

func runReseal(report func(any, error) int, wantPlan func() (plans.Plan, bool)) int {
	p, ok := wantPlan()
	if !ok {
		return 2
	}
	return report(p.Reseal(time.Now()))
}

func runSignID(ctx context.Context, request plans.SignRequest, c plans.Config, positional []string, stdout io.Writer, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 {
		fmt.Fprint(stderr, "agent-plan sign-id: takes [--plan PLAN] [--session ID] [--branch B]... [--worktree DIR] [--base REF]\n")
		return 2
	}
	if request.Session == "" {
		_, request.Session = plans.EnvSession(env.From(ctx))
	}
	top, current := checkout(ctx)
	if request.Worktree != "" {
		top = request.Worktree
		_, current = checkoutAt(ctx, request.Worktree)
	}
	if len(request.Branches) == 0 && current != "" {
		request.Branches = multi{current}
	}
	request.Worktree = top
	id, err := c.RequestSign(ctx, request, time.Now())
	if err != nil {
		return report(nil, err)
	}
	fmt.Fprintln(stdout, id)
	return 0
}

func runSignResult(check bool, wait bool, timeout time.Duration, c plans.Config, positional []string, stdout io.Writer, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 1 {
		fmt.Fprint(stderr, "agent-plan sign-result: takes ID [--check] [--wait [--timeout DURATION]]\n")
		return 2
	}
	if wait {
		if err := awaitSignResult(c, positional[0], timeout); err != nil {
			return report(nil, err)
		}
	}
	ds, err := c.SignResults(positional[0], !check, time.Now())
	if err != nil {
		return report(nil, err)
	}
	if len(ds) == 0 {
		if !check {
			fmt.Fprintf(stderr, "agent-plan sign-result: no result of sign-pass %s is logged yet\n", positional[0])
		}
		return 1
	}
	if !check {
		for _, d := range ds {
			line := d.Line()
			if d.Delivered {
				line += " (already delivered)"
			}
			fmt.Fprintln(stdout, line)
		}
	}
	return 0
}

func runVisual(ctx context.Context, o plans.VisualOptions, span, drawing, tape string, c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) < 1 || len(positional) > 2 || (span == "") != (drawing == "") {
		fmt.Fprint(stderr, "agent-plan visual: takes PLAN --branch B --range BASE..TIP --diagram ID [--caption C], "+
			"PLAN --branch B (--tape FILE | --url URL) --caption C, or PLAN VID --url URL\n")
		return 2
	}
	p, err := c.Open(positional[0])
	if err != nil {
		return report(nil, err)
	}
	if len(positional) == 2 {
		o.Entry = positional[1]
	}
	if tape != "" {
		if o.Tape, err = readTextFile(ctx, "--tape", tape); err != nil {
			return report(nil, err)
		}
	}
	if drawing != "" {
		top, _ := checkout(ctx)
		if top == "" {
			return report(nil, refusal.New("--range is resolved in the worktree agent-plan runs in, and this is none. Run `agent-plan visual` in the worktree of the reviewed change"))
		}
		d, err := plans.ReadDiagram(ctx, top, span, drawing)
		if err != nil {
			return report(nil, err)
		}
		o.Diagram = &d
	}
	return report(p.Visual(o, time.Now()))
}

func visualFlags(command string, given map[string]bool, stderr io.Writer) bool {
	for _, f := range []string{"range", "diagram", "caption", "tape", "url"} {
		if given[f] && command != "visual" {
			fmt.Fprintf(stderr, "agent-plan %s: --%s is visual's\n", command, f)
			return false
		}
	}
	return true
}

func runBrags(c plans.Config, positional []string, stderr io.Writer, report func(any, error) int) int {
	if len(positional) != 0 {
		fmt.Fprint(stderr, "agent-plan brags: takes no PLAN\n")
		return 2
	}
	items, err := c.PendingBrags()
	if items == nil {
		return report(nil, err)
	}
	report(items, nil)
	if err != nil {
		fmt.Fprintf(stderr, "agent-plan: %s\n", err)
		return 1
	}
	return 0
}

func runNotes(command, date, pr, text string, c plans.Config, positional []string, given map[string]bool, stderr io.Writer, report func(any, error) int) int {
	day, err := time.ParseInLocation("2006-01-02", date, time.Local)
	switch {
	case command == "digest" && (len(positional) != 0 || !given["text"] || err != nil):
		fmt.Fprint(stderr, "agent-plan digest: takes --date YYYY-MM-DD (--text TEXT | --text-file F)\n")
		return 2
	case command == "brag" && (len(positional) != 2 || given["title"] || err != nil):
		fmt.Fprint(stderr, "agent-plan brag: takes PLAN QID --pr OWNER/NAME#N --date YYYY-MM-DD\n")
		return 2
	case command == "digest":
		return report(c.WriteDigest(day, text))
	}
	return report(c.WriteBragItem(plans.BragItemOptions{Day: day, PR: pr, Plan: positional[0], Question: positional[1]}))
}

func notesFlags(command string, given map[string]bool, stderr io.Writer) bool {
	for _, f := range []string{"date", "pr"} {
		if given[f] && command != "digest" && command != "brag" {
			fmt.Fprintf(stderr, "agent-plan %s: --%s is digest's and brag's\n", command, f)
			return false
		}
	}
	return true
}

func commandFlags(command string, flags *flag.FlagSet, unset bool, signPlan string, stderr io.Writer) (map[string]bool, bool) {
	if unset && command != "postpone" && command != "after" {
		fmt.Fprintf(stderr, "agent-plan %s: --clear is postpone's and after's\n", command)
		return nil, false
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if allowed := map[string]string{"audit": "json", "acknowledge": "evidence"}[command]; allowed != "" {
		return given, onlyFlag(command, allowed, given, stderr)
	}
	if !planFlags(command, given, signPlan, stderr) {
		return nil, false
	}
	if given["chosen"] && command != "find" {
		fmt.Fprintf(stderr, "agent-plan %s: --chosen is find's\n", command)
		return nil, false
	}
	if given["base"] && command != "sign-id" {
		fmt.Fprintf(stderr, "agent-plan %s: --base is sign-id's\n", command)
		return nil, false
	}
	if given["reason"] && command != "unfile" {
		fmt.Fprintf(stderr, "agent-plan %s: --reason is unfile's\n", command)
		return nil, false
	}
	textual := map[string]bool{"step": true, "part": true, "edit": true, "section": true, "digest": true}
	if given["text"] && !textual[command] {
		fmt.Fprintf(stderr, "agent-plan %s: --text is step's, part's, edit's, section's and digest's\n", command)
		return nil, false
	}
	return given, visualFlags(command, given, stderr) && notesFlags(command, given, stderr) && batchFlags(command, given, stderr)
}

// batchFlags reports whether --events-file, if given, comes with log and
// none of the flags its lines give.
func batchFlags(command string, given map[string]bool, stderr io.Writer) bool {
	if !given["events-file"] {
		return true
	}
	if command != "log" {
		fmt.Fprintf(stderr, "agent-plan %s: --events-file is log's\n", command)
		return false
	}
	for _, name := range eventFlags {
		if given[name] {
			fmt.Fprintf(stderr, "agent-plan log: --events-file gives each event's flags in its lines, so --%s goes there\n", name)
			return false
		}
	}
	return true
}

// planFlags reports whether command takes the --plan and --workstream
// given, saying why not on stderr: sign-id takes one plan, new one
// workstream, and open any number of each.
func planFlags(command string, given map[string]bool, signPlan string, stderr io.Writer) bool {
	if given["plan"] {
		if command != "sign-id" && command != "open" {
			fmt.Fprintf(stderr, "agent-plan %s: --plan is sign-id's and open's\n", command)
			return false
		}
		if command == "sign-id" && signPlan == "" {
			fmt.Fprint(stderr, "agent-plan sign-id: --plan needs a plan file or name; pass a known plan or omit --plan for automatic selection\n")
			return false
		}
	}
	if given["workstream"] && command != "new" && command != "open" {
		fmt.Fprintf(stderr, "agent-plan %s: --workstream is new's and open's\n", command)
		return false
	}
	return true
}

func onlyFlag(command, allowed string, given map[string]bool, stderr io.Writer) bool {
	for name := range given {
		if name != allowed {
			fmt.Fprintf(stderr, "agent-plan %s: only --%s is accepted, not --%s\n", command, allowed, name)
			return false
		}
	}
	return true
}

func commandText(ctx context.Context, command, textFile string, text, context *string, given map[string]bool, stdout, stderr io.Writer) int {
	fills, ok := map[string]string{"step": "text", "part": "text", "edit": "text", "section": "text", "digest": "text", "ask": "context",
		"followup": "context"}[command]
	into := map[string]*string{"text": text, "context": context}[fills]
	switch {
	case !ok:
		fmt.Fprintf(stderr, "agent-plan %s: --text-file is step's, part's, edit's, section's and digest's, and ask's and followup's for the context\n", command)
		return 2
	case given["text"] || given["context"]:
		fmt.Fprintf(stderr, "agent-plan %s: --text-file takes the place of --text and --context; give one of them\n", command)
		return 2
	}
	data, err := readTextFile(ctx, "--text-file", textFile)
	if err != nil {
		return cli.Report("agent-plan", nil, err, 0, stdout, stderr)
	}
	*into, given[fills] = data, true
	return 0
}

func reportLinked(ctx context.Context, c plans.Config, p plans.Plan, result any, err error, report func(any, error) int, stderr io.Writer) int {
	code := report(result, err)
	if err != nil {
		return code
	}
	linked, err := c.LinkEvidence(ctx, p.File(), time.Now())
	for _, r := range linked {
		fmt.Fprintf(stderr, "agent-plan: linked %s to %s: %s\n", p.Name, r.Plan, strings.Join(r.Evidence, " "))
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-plan: linking related plans: %s\n", err)
	}
	return code
}

func awaitSignResult(c plans.Config, id string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ds, err := c.SignResults(id, false, time.Now())
		if err != nil {
			return err
		}
		left := time.Until(deadline)
		if len(ds) > 0 || left <= 0 {
			break
		}
		time.Sleep(min(signPoll, left))
	}
	return nil
}

func lastValue(values multi) string {
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
