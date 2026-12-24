// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/runbooks"
	"unheaded/pkg/zhenrag"
)

const helpText = "**Zhenai Commands** (no LLM needed):\n" + `
**Operations:**
- ` + "`kingdom status`" + ` — services, memory, disk
- ` + "`health` / `status`" + ` — service health sweep
- ` + "`drift check` / `bailiff`" + ` — which services should answer and do not
- ` + "`trust level`" + ` — show current trust level

**Runbooks:**
- ` + "`list runbooks`" + ` — show every runbook by category
- To run one: ` + "`zhen-cli`, `/runbook exec <name>`, then `/confirm <token>`" + `

**Scheduling** (zhen-agentd -scheduler; approved runbooks only):
- ` + "`list schedules`" + ` — show all scheduled jobs and their last run
- ` + "`emergency stop`" + ` — pause the scheduler at once
- To change the schedule or resume: ` + "`zhen-cli`, `/schedule add`, `/schedule remove` or `/schedule resume`, then `/confirm <token>`" + `
- Example: ` + "`/schedule add ioc-audit 24h security/ioc-audit`" + `

**Memory:**
- ` + "`recall <topic>`" + ` — search past conversations
- ` + "`what did we decide about <X>`" + ` — find decisions

**Config:**
- ` + "`generate nginx|systemd|haproxy <service> [port]`" + ` — generate config templates

Type anything else to ask Zhenai. The answer comes from the model, through zhen-agentd's gate.`

// maxRefusal is over the longest sentence the daemon has for a job it holds
// back: a runbook's path and why it is not approved.
const maxRefusal = 600

// interval is how often a job may run, as zhen-agentd writes it: 30m, 6h,
// daily@03:00, weekly@sun@03:00. The daemon says what is wrong with one.
var interval = regexp.MustCompile(`^([0-9]+[mh]|(daily|weekly)@\S+)$`)

// plain is a line as a command's words: without the space and the punctuation
// round each, so that "emergency stop!" stops.
func plain(line string) string {
	var words []string
	for _, w := range strings.Fields(line) {
		if w = strings.TrimFunc(w, func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsNumber(c) }); w != "" {
			words = append(words, w)
		}
	}
	return strings.Join(words, " ")
}

// command answers a question that is one of the chat's commands, as Markdown,
// without the model. ok is false for any other question.
func (c *Chat) command(ctx context.Context, who gate.Person, question string) (answer string, ok bool) {
	q := strings.ToLower(question)
	if q == "?" {
		return helpText, true
	}
	switch plain(q) {
	case "help", "commands", "list commands":
		return helpText, true
	case "kingdom status", "kingdom", "full status", "dashboard":
		return c.kingdomCommand(ctx), true
	case "health", "service health", "check health", "status":
		return c.healthCommand(ctx), true
	case "drift check", "bailiff", "check drift", "drift":
		return c.driftCommand(ctx), true
	case "list runbooks", "show runbooks", "runbooks":
		return c.listRunbooks(), true
	case "list schedules", "schedules", "show schedules":
		return c.listSchedules(ctx, who), true
	case "resume schedules", "resume scheduler":
		reply, err := c.cfg.Daemon.PauseScheduler(ctx, who, false)
		return c.scheduled(who, reply, err, "Resume error", "Scheduler resumed: due jobs start on the next tick."), true
	case "emergency stop", "stop all", "kill all":
		reply, err := c.cfg.Daemon.PauseScheduler(ctx, who, true)
		return c.scheduled(who, reply, err, "**EMERGENCY STOP FAILED**", "**EMERGENCY STOP**: the scheduler is paused; no scheduled runbook starts until you resume it: "+
			"`/schedule resume` in `zhen-cli`, then `/confirm <token>`. A run already in flight finishes (zhen-agentd caps it at 10 minutes)."), true
	case "trust":
		return c.trust(), true
	}
	words := strings.Fields(q)
	switch first, rest := words[0], words[1:]; first {
	case "run", "execute":
		// A live run answers to a person at the daemon's gate, and a chat line
		// is no such answer. Only a listed name makes this a command.
		if len(rest) > 0 {
			r, err := runbooks.Find(c.runbooks(), rest[len(rest)-1])
			switch {
			case err == nil:
				return "Runbooks do not run from chat. Use `zhen-cli`: `/runbook exec " + r.Path + "`, then `/confirm <token>`.", true
			case !errors.Is(err, runbooks.ErrUnknown):
				return "Runbooks do not run from chat, and " + err.Error() + ".", true
			}
		}
	case "generate":
		return generate(rest), true
	case "schedule":
		// Nothing looser: an everyday sentence can begin with these words.
		if len(rest) == 3 && rest[1] == "every" && interval.MatchString(rest[2]) {
			return c.schedule(ctx, who, rest[0], rest[2]), true
		}
	case "unschedule":
		if len(rest) == 1 {
			reply, err := c.cfg.Daemon.Unschedule(ctx, who, rest[0])
			return c.scheduled(who, reply, err, "Unschedule error", "Unscheduled `"+rest[0]+"`."), true
		}
	}
	if strings.Contains(q, "trust level") {
		return c.trust(), true
	}
	return c.cfg.Well.Command(ctx, question)
}

func (c *Chat) listRunbooks() string {
	if c.cfg.RunbooksDir == "" {
		return "There are no runbooks here: ZHEN_PROJECT_ROOT is not set."
	}
	list := c.runbooks()
	var categories []string
	names := map[string][]string{}
	for _, r := range list { // in the order of their paths, so each category's are together
		category := or(r.Category, ".")
		if names[category] == nil {
			categories = append(categories, category)
		}
		name := r.Path // the one /runbook exec takes
		if text, err := runbooks.Read(c.cfg.RunbooksDir, r); err == nil {
			about, _ := runbooks.Describe(text)
			if other := about.OtherName(r); other != "" {
				name += " (calls itself " + zhenrag.OneLine(other, maxPathRunes) + ")"
			}
		}
		names[category] = append(names[category], name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**%d runbooks available:**\n\n", len(list))
	for _, category := range categories {
		fmt.Fprintf(&b, "\n**%s/** (%d)\n", category, len(names[category]))
		for _, name := range names[category] {
			b.WriteString("  - " + name + "\n")
		}
	}
	b.WriteString("\nTo run one: `zhen-cli`, `/runbook exec <name>`")
	return b.String()
}

func (c *Chat) trust() string {
	text := fmt.Sprintf("**Zhenai Trust Level: %d**\n", c.cfg.TrustLevel)
	for i, level := range []string{"Read-only", "Write (high/critical need approval)", "Autonomous"} {
		text += fmt.Sprintf("\nLevel %d: %s", i+1, level)
		if i+1 == c.cfg.TrustLevel {
			text += " ← current"
		}
	}
	return text
}

// ── the scheduler ───────────────────────────────────────────────────────

// scheduled is done when the daemon did it, or why it did not.
func (c *Chat) scheduled(who gate.Person, reply agentd.Reply, err error, failed, done string) string {
	switch {
	case err != nil:
		status, sentence := agentd.Refusal(err)
		c.cfg.Log.Warn().Err(err).Str("subject", who.Subject()).Msg("a schedule command was not carried out")
		return fmt.Sprintf("%s (%d): %s", failed, status, sentence)
	case reply.Status != http.StatusOK:
		return fmt.Sprintf("%s (%d): %s", failed, reply.Status, clip(reply.Reason(), maxRefusal))
	}
	return done
}

func (c *Chat) schedule(ctx context.Context, who gate.Person, name, every string) string {
	reply, err := c.cfg.Daemon.Schedule(ctx, who, name, every)
	var body struct {
		Result agentd.Job `json:"result"`
	}
	_ = json.Unmarshal(reply.Body, &body) // without it the answer has question marks
	job := body.Result
	return c.scheduled(who, reply, err, "Schedule error",
		fmt.Sprintf("Scheduled `%s` (`%s`) every %s; next run %s.", or(job.Name, name), or(job.Runbook, "?"), every, or(job.NextDue, "?")))
}

func (c *Chat) listSchedules(ctx context.Context, who gate.Person) string {
	reply, err := c.cfg.Daemon.Schedules(ctx, who)
	var jobs agentd.Jobs
	if err == nil && reply.Status == http.StatusOK && json.Unmarshal(reply.Body, &jobs) != nil {
		err = agentd.ErrBadReply
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Scheduled Jobs (%d):**\n\n", len(jobs.Jobs))
	for _, j := range jobs.Jobs {
		dot, state := "○", "disabled"
		switch {
		case j.Refused != "":
			state = "REFUSED, not run"
		case j.Enabled:
			dot, state = "●", "ENABLED"
		}
		fmt.Fprintf(&b, "  %s `%s` — `%s` %s [%s] last: %s", dot, j.Name, j.Runbook, j.Every, state, or(j.LastStatus, "never run"))
		if j.LastError != "" {
			b.WriteString(" (" + clip(j.LastError, 120) + ")")
		}
		b.WriteString("\n")
		if j.Refused != "" {
			b.WriteString("      refused: " + clip(j.Refused, maxRefusal) + "\n")
			if j.Note != "" {
				b.WriteString("      " + clip(j.Note, maxRefusal) + "\n")
			}
		}
	}
	if jobs.Paused {
		b.WriteString("\n**Paused** (emergency stop): no job starts until `/schedule resume` in `zhen-cli`.\n")
	}
	b.WriteString("\nScheduler: `zhen-agentd -scheduler` (config " + or(jobs.Config, "?") + ").")
	return c.scheduled(who, reply, err, "Schedule list error", b.String())
}

// ── config templates ────────────────────────────────────────────────────

const (
	generateUsage = "Usage: `generate nginx|systemd|haproxy <service> [port]`"
	usualPort     = 8080
)

var serviceName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// templates are configs with SERVICE and PORT where the service's name and
// port go.
//
//go:embed templates
var templates embed.FS

// fences are the kinds there are, and how each is marked on the page.
var fences = map[string]string{"nginx": "nginx", "systemd": "systemd", "haproxy": ""}

// generate is a config for a service: its kind, the service's name and its
// port. The name goes into a file, so it is a name and nothing else.
func generate(words []string) string {
	if len(words) < 2 {
		return generateUsage
	}
	kind, name, port := words[0], words[1], usualPort
	fence, ok := fences[kind]
	text, err := templates.ReadFile("templates/" + kind + ".txt")
	if !ok || err != nil {
		return "Unknown config type: `" + kind + "`. Use nginx, systemd, or haproxy."
	}
	if len(words) > 2 {
		if port, err = strconv.Atoi(words[2]); err != nil {
			return generateUsage
		}
	}
	if !serviceName.MatchString(name) || port < 1 || port > 65535 {
		return generateUsage
	}
	config := strings.NewReplacer("PORT=PORT", "PORT="+strconv.Itoa(port), "SERVICE", name, "PORT", strconv.Itoa(port)).Replace(strings.TrimSpace(string(text)))
	return fmt.Sprintf("**Generated %s config for %s (port %d):**\n\n```%s\n%s\n```", kind, name, port, fence, config)
}
