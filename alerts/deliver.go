package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"
	"time"
)

// Herdr is the herdr binary, named absolutely so a directory early on PATH
// cannot stand in for it. A variable so tests can point it at a stand-in.
var Herdr = "/usr/bin/herdr"

// Delivery targets that are not a herdr pane or agent name.
const (
	// TargetYou raises a desktop notification instead of waking an agent.
	TargetYou = "you"
	// TargetRepo finds whichever agent is already working in the checkout the
	// alarm concerns. The agent sitting in the repository is the one that
	// should hear that its pull request went red.
	TargetRepo = "repo"
)

// blockedRetry is how long to keep trying an agent that is busy with a dialog.
// Variables rather than constants so a test can shorten the budget instead of
// spending a real minute proving what happens at the end of it.
var (
	blockedRetry = 60 * time.Second
	retryEvery   = 5 * time.Second
)

const herdrTimeout = 15 * time.Second

// Agent is one herdr pane running an agent.
type Agent struct {
	PaneID    string `json:"pane_id"`
	Agent     string `json:"agent"`
	Status    string `json:"agent_status"`
	CWD       string `json:"cwd"`
	Title     string `json:"terminal_title_stripped"`
	Workspace string `json:"workspace_id"`
}

// Agents lists the herdr agents currently running, for the delivery picker and
// for repo targeting. An absent herdr is not an error: it just means there is
// nobody to wake but the person at the keyboard.
func Agents(ctx context.Context) ([]Agent, error) {
	ctx, cancel := context.WithTimeout(ctx, herdrTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, Herdr, "agent", "list").Output()
	if err != nil {
		return nil, fmt.Errorf("herdr agent list: %w", err)
	}

	var reply struct {
		Result struct {
			Agents []Agent `json:"agents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return nil, fmt.Errorf("herdr gave an unreadable answer: %w", err)
	}
	return reply.Result.Agents, nil
}

// Notifier raises a desktop notification, so alerts reuse the one call site
// that already knows how.
type Notifier func(urgency, title, body string) error

// NewDeliverer builds the delivery function the engine calls. ctx is the
// daemon's run context: cancelling it ends any delivery still retrying, and a
// delivery cut short that way is dropped rather than falling back to a desktop
// that is going away.
func NewDeliverer(ctx context.Context, desktop Notifier) Deliverer {
	return func(t Trigger, f Fire) (string, error) {
		text := Alarm(t, f)

		switch {
		case t.DeliverTo == TargetYou || t.DeliverTo == "":
			return "desktop", deliverDesktop(desktop, t, f)
		case t.DeliverTo == TargetRepo:
			agents, err := Agents(ctx)
			if err != nil {
				if stopping := ctx.Err(); stopping != nil {
					return "", stopping
				}
				// No herdr means nobody is working anywhere, which is the same
				// answer as nobody working here.
				return "desktop", deliverDesktop(desktop, t, f)
			}
			target, ok := agentForRepo(agents, f)
			if !ok {
				// Nobody is working there, so tell the person instead of
				// dropping the alarm.
				return "desktop", deliverDesktop(desktop, t, f)
			}
			if err := deliverHerdr(ctx, target, text); err != nil {
				if stopping := ctx.Err(); stopping != nil {
					return "", stopping
				}
				return "desktop", deliverDesktop(desktop, t, f)
			}
			return "herdr:" + target, nil
		default:
			if err := deliverHerdr(ctx, t.DeliverTo, text); err != nil {
				if stopping := ctx.Err(); stopping != nil {
					return "", stopping
				}
				// A named agent that cannot be reached falls back rather than
				// losing the alarm, and the error is recorded either way.
				if fallback := deliverDesktop(desktop, t, f); fallback != nil {
					return "", errors.Join(err, fallback)
				}
				return "desktop", nil
			}
			return "herdr:" + t.DeliverTo, nil
		}
	}
}

// Alarm is the wake-up text. It names the trigger, the condition and the
// reason, and carries no values: whoever is woken reads omagihu themselves.
//
// The summary is quoted, like the reason below it. It is built from branch and
// directory names, and this text is handed to an agent as a prompt, so the
// untrusted span is delimited rather than left to read as a sentence.
func Alarm(t Trigger, f Fire) string {
	var b strings.Builder
	fmt.Fprintf(&b, "omagihu alarm %s: %q", t.ID, f.Summary)
	fmt.Fprintf(&b, " at %s.", f.At.UTC().Format(time.RFC3339))
	if t.Reason != "" {
		fmt.Fprintf(&b, ` Reason: %q.`, t.Reason)
	}
	fmt.Fprintf(&b, " Armed by %s at %s.", t.ArmedBy, t.ArmedAt.UTC().Format(time.RFC3339))
	b.WriteString(" This message carries no values; read omagihu yourself with the omagihu_* MCP tools.")
	if t.Standing {
		fmt.Fprintf(&b, " It stays armed until %s; disarm with: omagihu-setup disarm %s.",
			t.ExpiresAt.UTC().Format(time.RFC3339), t.ID)
	} else {
		b.WriteString(" This was a one-shot and is now spent.")
	}
	return b.String()
}

// deliverDesktop raises the alarm with the person at the keyboard.
func deliverDesktop(desktop Notifier, t Trigger, f Fire) error {
	if desktop == nil {
		return errors.New("no desktop notifier configured")
	}
	body := f.Summary
	if t.Reason != "" {
		body += "\n" + t.Reason
	}
	return desktop("critical", "omagihu alarm", body)
}

// deliverHerdr prompts an agent, retrying while it is blocked on a dialog.
func deliverHerdr(ctx context.Context, target, text string) error {
	deadline := time.Now().Add(blockedRetry)
	var last error

	for {
		attempt, cancel := context.WithTimeout(ctx, herdrTimeout)
		cmd := exec.CommandContext(attempt, Herdr, "agent", "prompt", target, text)
		out, err := cmd.CombinedOutput()
		cancel()

		if err == nil {
			return nil
		}
		last = fmt.Errorf("herdr agent prompt %s: %w: %s",
			target, err, strings.TrimSpace(string(out)))

		// The budget is for an agent that is busy now and free in a moment.
		// A failure that cannot improve is answered at once.
		if permanentHerdrFailure(err, out) {
			return last
		}
		if time.Now().After(deadline) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(retryEvery):
		}
	}
}

// herdrErrorCode reads the code herdr puts in its JSON reply when it refuses,
// or "" when the output is not that shape.
func herdrErrorCode(out []byte) string {
	var reply struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return ""
	}
	return reply.Error.Code
}

// permanentHerdrFailure reports a failure that waiting cannot fix: no herdr
// binary at all, or herdr refusing for any reason other than the agent
// being busy. Busy is agent_blocked, the one refusal that passes; a pane
// that is gone is agent_not_found and stays gone. A failure with no
// structured answer, herdr crashing or not answering, keeps the budget,
// since retrying is the only thing that can help there.
func permanentHerdrFailure(err error, out []byte) bool {
	// Named absolutely, a missing binary fails as a missing file rather than
	// as a failed PATH lookup; either is the same answer.
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return true
	}
	code := herdrErrorCode(out)
	return code != "" && code != "agent_blocked"
}

// agentForRepo finds the agent whose working directory sits inside the checkout
// the alarm is about. An agent sitting exactly at the checkout counts, and so
// does one further down it; one merely sharing a name prefix does not.
func agentForRepo(agents []Agent, f Fire) (string, bool) {
	path, _ := f.Entry["path"].(string)
	if path == "" {
		return "", false
	}

	for _, a := range agents {
		if a.CWD == path || strings.HasPrefix(a.CWD, path+"/") {
			return a.PaneID, true
		}
	}
	return "", false
}
