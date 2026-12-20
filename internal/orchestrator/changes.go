package orchestrator

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"ritam/internal/domain"
	"ritam/internal/ports"
)

// metaChangeReverted marks the note telling an agent the human reverted
// its change.
const metaChangeReverted = "change-reverted"

// ChangeReverted records that the human reverted a change set, as an
// event, and tells the agent that made it, so that it does not put the
// change back of its own accord. A task that is not running gets the note
// at its next run; a cancelled one, which never runs again, only the event.
func (o *Orchestrator) ChangeReverted(ctx context.Context, cs *domain.ChangeSet, r ports.RevertReport) {
	what := fmt.Sprintf("%s (%s)", cs.ID, countFiles(r.Reverted()))
	them := "it"
	if len(r.Skipped) > 0 {
		what = fmt.Sprintf("%d of the %d files of %s", r.Reverted(), r.Reverted()+len(r.Skipped), cs.ID)
		them = "them"
	}
	o.Events.emit(ctx, domain.EvtChangeReverted, cs.TaskID, domain.HumanAgentID, "the human reverted "+what,
		map[string]string{
			"changeSet": string(cs.ID), "author": string(cs.AgentID), "state": string(cs.State),
			"restored": strconv.Itoa(len(r.Restored)), "removed": strconv.Itoa(len(r.Removed)),
			"skipped": strconv.Itoa(len(r.Skipped)),
		})
	// A change taken out of the workspace no longer holds a decision back.
	o.gatesMoved(ctx, cs.TaskID)
	if cs.External() || r.Reverted() == 0 {
		return
	}
	t, err := o.Tasks.Get(ctx, cs.TaskID)
	if err != nil {
		o.log.Warn("tell an agent its change was reverted", "taskId", string(cs.TaskID), "error", err)
		return
	}
	if t.State == domain.TaskCancelled || !t.HasParticipant(cs.AgentID) && t.AuthorityAgent != cs.AgentID {
		return
	}
	m := &domain.Message{
		FromAgent: domain.OrchestratorID,
		ToAgent:   cs.AgentID,
		Type:      domain.MsgInformation,
		Content:   fmt.Sprintf("The human reverted %s. Do not reapply %s unless asked.", what, them),
		Metadata:  map[string]string{domain.MetaOrchestrator: metaChangeReverted},
	}
	if err := o.deliverOrQueue(ctx, t, m); err != nil {
		o.log.Warn("tell an agent its change was reverted", "taskId", string(t.ID), "agentId", string(cs.AgentID),
			"error", err)
	}
}

// metaChangeConflicted marks the note telling an agent its change did not
// land in the workspace.
const metaChangeConflicted = "change-conflicted"

// landedNamed is how many conflicting files a note or an event names; the
// rest are counted.
const landedNamed = 5

// ChangeLanded records that a lane's change set was landed in the
// workspace, as an event naming what was written, merged and removed. Its
// author is not told: its lane holds the change already.
func (o *Orchestrator) ChangeLanded(ctx context.Context, cs *domain.ChangeSet, r ports.LandReport) {
	var did []string
	for _, n := range []struct {
		files []string
		what  string
	}{{r.Written, "written"}, {r.Merged, "merged"}, {r.Removed, "removed"}, {r.Already, "already there"}} {
		if len(n.files) > 0 {
			did = append(did, countFiles(len(n.files))+" "+n.what)
		}
	}
	summary := fmt.Sprintf("%s of %s landed in the workspace", cs.ID, cs.AgentID)
	if len(did) > 0 {
		summary += ": " + strings.Join(did, ", ")
	}
	if len(r.Skipped) > 0 {
		summary += fmt.Sprintf("; %s .gitignore ignores left out", countFiles(len(r.Skipped)))
	}
	o.Events.emit(ctx, domain.EvtChangeLanded, cs.TaskID, cs.AgentID, summary, map[string]string{
		"changeSet": string(cs.ID), "author": string(cs.AgentID), "lane": cs.Lane, "hash": cs.Hash,
		"written": strconv.Itoa(len(r.Written)), "merged": strconv.Itoa(len(r.Merged)),
		"removed": strconv.Itoa(len(r.Removed)), "already": strconv.Itoa(len(r.Already)),
		"skipped": strconv.Itoa(len(r.Skipped)), "files": strconv.Itoa(r.Landed()),
	})
	// A landed change set holds a decision back no more.
	o.gatesMoved(ctx, cs.TaskID)
}

// ChangeNotLanded records that a lane's change set did not land, now
// conflicted, as an event naming the files and why, and tells its author.
// Nothing of it was landed, unless the landing stopped part-way and could
// not be taken back (r.Journal), which the human has to look at. A task
// that is not running gets the note at its next run; a cancelled one only
// the event.
func (o *Orchestrator) ChangeNotLanded(ctx context.Context, cs *domain.ChangeSet, r ports.LandReport) {
	var named []string
	for i, p := range r.Conflicts {
		if i == landedNamed {
			named = append(named, fmt.Sprintf("and %d more", len(r.Conflicts)-landedNamed))
			break
		}
		named = append(named, quotedPath(p)+" ("+oneLine(r.Reason[p])+")")
	}
	why := strings.Join(named, "; ")
	summary := fmt.Sprintf("%s of %s did not land: %s", cs.ID, cs.AgentID, why)
	d := map[string]string{"changeSet": string(cs.ID), "author": string(cs.AgentID), "lane": cs.Lane,
		"conflicts": strconv.Itoa(len(r.Conflicts)), "files": why}
	if len(r.Conflicts) > 0 {
		d["reason"] = r.Reason[r.Conflicts[0]]
	}
	if r.Journal != "" {
		d["journal"] = r.Journal
		summary = fmt.Sprintf("the landing of %s of %s stopped part-way and could not be taken back; "+
			"what it left is in its journal, %s", cs.ID, cs.AgentID, r.Journal)
	}
	o.Events.emit(ctx, domain.EvtChangeConflicted, cs.TaskID, cs.AgentID, summary, d)
	o.gatesMoved(ctx, cs.TaskID)
	if cs.External() {
		return
	}
	t, err := o.Tasks.Get(ctx, cs.TaskID)
	if err != nil {
		o.log.Warn("tell an agent its change did not land", "taskId", string(cs.TaskID), "error", err)
		return
	}
	if t.State == domain.TaskCancelled || !t.HasParticipant(cs.AgentID) && t.AuthorityAgent != cs.AgentID {
		return
	}
	content := fmt.Sprintf("Your change %s was not landed in the workspace: it conflicts with what changed "+
		"there since your lane was made: %s. Nothing of it was applied, and your lane is as you left it.",
		cs.ID, why)
	if r.Journal != "" {
		content = fmt.Sprintf("Your change %s was not landed whole: the landing stopped part-way and could not "+
			"be taken back, so the workspace may hold part of it until the human has looked. Your lane is as "+
			"you left it.", cs.ID)
	}
	m := &domain.Message{
		FromAgent: domain.OrchestratorID,
		ToAgent:   cs.AgentID,
		Type:      domain.MsgInformation,
		Content:   content,
		Metadata:  map[string]string{domain.MetaOrchestrator: metaChangeConflicted},
	}
	if err := o.deliverOrQueue(ctx, t, m); err != nil {
		o.log.Warn("tell an agent its change did not land", "taskId", string(t.ID), "agentId", string(cs.AgentID),
			"error", err)
	}
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return strconv.Itoa(n) + " files"
}
