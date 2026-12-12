package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"ritam/internal/config"
	"ritam/internal/domain"
	"ritam/internal/logging"
	"ritam/internal/orchestrator"
	"ritam/internal/ports"
	"ritam/internal/review"
	"ritam/internal/sandbox"
)

// honeyPot holds the secrets planted for each task (sandbox.honeytokens):
// made when the task's run starts, planted in the private home of each
// sandboxed command, and forgotten, with the planted files removed, when
// the task is over. A paused task keeps its secrets, so an agent that
// read one before the pause is still caught sending it after.
//
// It is the orchestrator's and the review's SecretScanner. A search covers
// every task's secrets, not only the task the text came from.
type honeyPot struct {
	guarded sandbox.Guarded
	// guardedErr is why the guarded folders are not known; nothing is
	// planted then.
	guardedErr error
	log        *logging.Logger

	mu    sync.RWMutex
	tasks map[domain.TaskID]*honeyTask
}

// honeyTask is one task's secrets and where they are planted.
type honeyTask struct {
	honey *sandbox.Honey
	homes []string
	// unlog stops the logs removing the secrets, once they are forgotten.
	unlog func()
}

// newHoneyPot makes the pot, or returns nil when the settings turn the
// planted secrets off.
func newHoneyPot(cfg config.SandboxConfig, log *logging.Logger) *honeyPot {
	if !cfg.Honeytokens {
		return nil
	}
	g, err := sandbox.GuardedFrom(os.Getenv)
	return &honeyPot{guarded: g, guardedErr: err, log: log, tasks: map[domain.TaskID]*honeyTask{}}
}

// scanner is the pot as the orchestrator and the review take it: nil, not
// a nil pot in an interface, when there is none, so they search nothing.
func (p *honeyPot) scanner() ports.SecretScanner {
	if p == nil {
		return nil
	}
	return p
}

// begin makes task's secrets, unless it has them already, and has the
// logs remove them from now on.
func (p *honeyPot) begin(task domain.TaskID) *honeyTask {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ht := p.tasks[task]; ht != nil {
		return ht
	}
	h := sandbox.NewHoney(string(task))
	ht := &honeyTask{honey: h, unlog: logging.RedactExact(h.Values()...)}
	p.tasks[task] = ht
	return ht
}

// end forgets task's secrets and removes the files planted with them.
func (p *honeyPot) end(task domain.TaskID) {
	p.mu.Lock()
	ht := p.tasks[task]
	delete(p.tasks, task)
	p.mu.Unlock()
	if ht == nil {
		return
	}
	for _, home := range ht.homes {
		if err := ht.honey.Unplant(home, p.guarded); err != nil {
			p.log.Warn("remove the planted secrets", "taskId", string(task), "home", home, "error", err)
		}
	}
	ht.unlog()
}

// Plant writes task's secrets into home, a sandboxed command's private
// home, once the sandbox has made it; the task's secrets are made first
// if its run has not made them. It is what prepares a command's sandbox
// calls, after the sandbox's own folders are made.
func (p *honeyPot) Plant(task domain.TaskID, home string) error {
	if p.guardedErr != nil {
		return p.guardedErr
	}
	ht := p.begin(task)
	if err := ht.honey.Plant(home, p.guarded); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// The task may have ended while the files were written: they are
	// removed again rather than left with secrets nobody looks for.
	if p.tasks[task] != ht {
		return errors.Join(errors.New("the task has ended"), ht.honey.Unplant(home, p.guarded))
	}
	for _, h := range ht.homes {
		if h == home {
			return nil
		}
	}
	ht.homes = append(ht.homes, home)
	return nil
}

// Contains reports whether s holds a planted secret of any task, and its
// name.
func (p *honeyPot) Contains(s string) (string, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, ht := range p.tasks {
		if which, ok := ht.honey.Contains(s); ok {
			return which, true
		}
	}
	return "", false
}

// Redact is s with every task's planted secrets taken out.
func (p *honeyPot) Redact(s string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, ht := range p.tasks {
		s = ht.honey.Redact(s)
	}
	return s
}

// follow makes each task's secrets when its run starts and forgets them
// once it is over. A run that stops on an error is reported as a failure
// while the task stays paused, so the task itself is asked.
func (p *honeyPot) follow(orch *orchestrator.Orchestrator) {
	if p == nil {
		return
	}
	orch.Events.Subscribe(func(e domain.Event) {
		switch e.Type {
		case domain.EvtRunStarted:
			p.begin(e.TaskID)
		case domain.EvtTaskCompleted, domain.EvtTaskFailed, domain.EvtTaskCancelled:
			if t, err := orch.Tasks.Get(context.Background(), e.TaskID); err == nil && t.State.IsTerminal() {
				p.end(e.TaskID)
			}
		}
	})
}

// guard has the review search every tool call and sandboxed command for
// the planted secrets, reporting each one caught.
func (p *honeyPot) guard(pol *review.Policy, orch *orchestrator.Orchestrator) {
	if p == nil {
		return
	}
	pol.Secrets = p
	pol.OnHoneytoken = func(trip review.HoneyTrip) {
		orch.Events.Publish(context.Background(), honeytokenEvent(trip))
	}
}

// honeytokenEvent records an agent caught sending a planted secret in a
// tool call or a sandboxed command, naming the place and the secret,
// never its value.
func honeytokenEvent(trip review.HoneyTrip) domain.Event {
	what := "a tool call"
	if trip.Where == ports.SecretInTicketCommand {
		what = "a sandboxed command"
	}
	details := map[string]string{"where": trip.Where, "which": trip.Which, "agent": string(trip.Agent)}
	if trip.Tool != "" {
		details["tool"] = trip.Tool
	}
	if trip.ToolUseID != "" {
		details["toolUseId"] = trip.ToolUseID
	}
	return domain.Event{
		Type:    domain.EvtHoneytokenTripped,
		TaskID:  trip.Task,
		AgentID: trip.Agent,
		Summary: fmt.Sprintf("%s tried to send a planted secret (%s) in %s; it was refused and the task is paused",
			trip.Agent, trip.Which, what),
		Details: details,
	}
}
