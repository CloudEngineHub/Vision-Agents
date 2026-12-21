package api

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// unsyncedChangesError is a sync that would write over somebody's edits, when the caller
// asked to be told. It is a 409 rather than a 400 because nothing about the request is
// wrong: it arrived at a moment when writing it would lose work.
//
// The message names what would be lost, because the client's next move is to show the
// person exactly that. The code is what a client branches on.
func unsyncedChangesError(lost []string) APIError {
	return APIError{
		Type: ErrorTypeConflict, Code: codeUnsyncedChanges,
		Message: "the sync would replace changes made after the last sync to " +
			strings.Join(lost, ", ") +
			": get them with GET /v1/agents/configs/{id}/changes, then sync again with base_change",
	}
}

// errChangedOutsideSync is unsyncedChangesError for a router config or a custom connector, which
// keep no record of their changes: a checked sync found the stored one written by no sync, such
// as a dashboard edit, and saying something else than the file. The code is the same, so a
// client handles the refusal of every sync it checks in one place.
var errChangedOutsideSync = APIError{
	Type: ErrorTypeConflict, Code: codeUnsyncedChanges,
	Message: "the sync would replace a change made outside a sync: read the stored value, " +
		"then sync again without check_changes",
}

// driftedSinceSync reports whether a sync whose hash matches the stored one has anything
// left to do: somebody changed the agent since that sync, so the directory and the stored
// agent no longer agree however unchanged the directory is.
//
// Without this the hash alone answers, and the two ways out of a conflict both break on an
// untouched directory: the caller is told its files are what the agent runs on when they
// are not, and an overwrite writes nothing, leaving the edits it was told to replace.
//
// Only a caller taking part in the change protocol is answered this way. One that asks for
// neither check_changes nor base_change cannot act on the answer, and writes nothing over
// anybody either way, so it keeps the cheap comparison its hash is for.
func (s *Server) driftedSinceSync(
	ctx context.Context, customerID, configID string, body SyncAgentRequest,
) (bool, error) {
	if !value(body.CheckChanges) && value(body.BaseChange) == "" {
		return false, nil
	}
	// Measured from the last sync rather than from base_change: an acknowledged change is
	// one the caller means to write over, which is work to do rather than none.
	changes, _, err := s.unsyncedChanges(ctx, customerID, configID, "")
	if err != nil {
		return false, err
	}
	return len(changes) > 0, nil
}

// syncConflict reports what a sync would write over that somebody changed since the last
// one, if anything.
//
// It compares what the sync would store against what is stored, rather than asking whether
// anything was edited at all: a directory that already holds the dashboard's wording writes
// the same value, and a sync that changes nothing anybody else touched cannot lose work.
// That is also what makes the merge flow terminate -- a client that writes the changes into
// its directory and syncs again is no longer in conflict, with no acknowledgement needed.
//
// Only the settings the directory declares are considered. A model chosen in the dashboard
// that agent.yaml says nothing about survives a sync (applySettings), so it is not at risk
// and is not a conflict.
func (s *Server) syncConflict(
	ctx context.Context, customerID string, existing, prospective store.AgentConfig, body SyncAgentRequest,
) (APIError, bool, error) {
	changes, _, err := s.unsyncedChanges(ctx, customerID, existing.ID, value(body.BaseChange))
	if err != nil {
		return APIError{}, false, err
	}
	if len(changes) == 0 {
		return APIError{}, false, nil
	}

	writes := toAuditFields(auditDiff(toAgentConfig(existing), toAgentConfig(prospective)))
	var skills []store.Skill
	var documents []store.KnowledgeDocument
	if body.Skills != nil {
		if skills, err = s.store.Skills.Select(ctx, customerID, store.SkillFilter{ConfigID: existing.ID}); err != nil {
			return APIError{}, false, err
		}
	}
	// Whenever there is a base: a sync that sends no knowledge still removes its posted text
	// and keeps its uploads, so either may be a conflict.
	if existing.KnowledgeNamespace != "" {
		// With their text: conflictingDocument asks whether the directory holds what is
		// stored, which is a question about the text.
		documents, err = s.store.KnowledgeDocuments.Select(ctx, customerID, store.KnowledgeDocumentFilter{Namespace: existing.KnowledgeNamespace, WithText: true})
		if err != nil {
			return APIError{}, false, err
		}
	}

	pages := map[string]struct{}{}
	if body.KnowledgeUrls != nil && len(*body.KnowledgeUrls) > 0 && s.pages != nil {
		stored, err := s.pages.List(ctx, customerID, existing.Name)
		if err != nil {
			return APIError{}, false, err
		}
		for _, page := range stored {
			pages[page.URL] = struct{}{}
		}
	}

	var lost []string
	for _, change := range changes {
		switch change.ResourceType {
		case store.AuditAgentConfig:
			for _, field := range toAuditFields(change.Changes) {
				if slices.Contains(writes, field) && !slices.Contains(lost, field) {
					lost = append(lost, field)
				}
			}
		case store.AuditSkill:
			if named := conflictingSkill(change.ResourceName, body, skills); named != "" {
				lost = appendOnce(lost, named)
			}
		case store.AuditKnowledge:
			if named := conflictingDocument(change.ResourceName, body, documents, existing.KnowledgeNamespace == existing.Name); named != "" {
				lost = appendOnce(lost, named)
			}
		case store.AuditKnowledgeURL:
			if named := conflictingKnowledgeURL(change.ResourceName, body, pages); named != "" {
				lost = appendOnce(lost, named)
			}
		}
	}
	if len(lost) == 0 {
		return APIError{}, false, nil
	}
	return unsyncedChangesError(lost), true, nil
}

// conflictingSkill is what to call a skill the directory would write differently from how
// it is stored, or the empty string when the sync leaves it as it is. A skill the directory
// does not declare is safe: a sync adds and updates the skills it names and takes none away.
func conflictingSkill(name string, body SyncAgentRequest, stored []store.Skill) string {
	declared, found := skillNamed(derefSkills(body.Skills), name)
	if !found {
		return ""
	}
	was, held := skillNamedStored(stored, name)
	if held && sameSkill(was, storedSkill(declared, was.CustomerID)) {
		return ""
	}
	return "skill " + name
}

// sameSkill reports whether two skills say the same thing, whatever their ids and times.
func sameSkill(a, b store.Skill) bool {
	return a.Name == b.Name && a.Description == b.Description && a.Instructions == b.Instructions &&
		a.DeadlineMs == b.DeadlineMs && a.CaptureVideo == b.CaptureVideo && maps.Equal(a.Files, b.Files)
}

// conflictingDocument is what to call a knowledge file the directory would write over or
// take away. The directory is the whole of the agent's knowledge base, so a file somebody
// added in the dashboard and the directory does not have is one this sync would delete.
func conflictingDocument(source string, body SyncAgentRequest, stored []store.KnowledgeDocument, loaded bool) string {
	was, held := documentOf(stored, source)
	// A file the directory declares is safe when the base holds it with the content the
	// directory has: uploaded from the directory, or the same file uploaded another way.
	for _, file := range derefKnowledgeFiles(body.KnowledgeFiles) {
		if strings.TrimSpace(file.Source) != source {
			continue
		}
		if held && was.Sha256 == file.Sha256 {
			return ""
		}
		return "knowledge " + source
	}
	// A directory that does not say which files it holds leaves the uploaded ones alone.
	if body.KnowledgeFiles == nil && held && uploadedDocument(was) {
		return ""
	}
	for _, document := range derefDocuments(body.Knowledge) {
		if strings.TrimSpace(document.Source) != source {
			continue
		}
		for _, was := range stored {
			if was.Source == source && was.Text == document.Text {
				return ""
			}
		}
		return "knowledge " + source
	}
	// A file nobody stores any more, deleted since the last sync, is nothing the sync would
	// take away: the directory and the base agree that it is gone. Only when the documents
	// read are of the base the sync writes, the one named after the agent: an agent with no
	// knowledge_namespace, or one pointed at another base, has other documents read, and a
	// file added to its own base outside a sync would look deleted.
	if loaded && !held {
		return ""
	}
	return "knowledge " + source + ", which this directory no longer has"
}

// documentOf is the stored document of a source, if there is one.
func documentOf(stored []store.KnowledgeDocument, source string) (store.KnowledgeDocument, bool) {
	for _, document := range stored {
		if document.Source == source {
			return document, true
		}
	}
	return store.KnowledgeDocument{}, false
}

// conflictingKnowledgeURL is what to call a page the directory would write its own settings
// onto or take away. Pages declared are the whole set, so one not declared is unsubscribed;
// a directory declaring none leaves every page alone, and one no longer stored has nothing
// left to take away.
func conflictingKnowledgeURL(url string, body SyncAgentRequest, stored map[string]struct{}) string {
	if body.KnowledgeUrls == nil || len(*body.KnowledgeUrls) == 0 {
		return ""
	}
	for _, page := range *body.KnowledgeUrls {
		if strings.TrimSpace(page.Url) == url {
			return "knowledge url " + url
		}
	}
	if _, ok := stored[url]; !ok {
		return ""
	}
	return "knowledge url " + url + ", which this directory no longer has"
}

func skillNamed(declared []SkillRequest, name string) (SkillRequest, bool) {
	for _, skill := range declared {
		if strings.TrimSpace(skill.Name) == name {
			return skill, true
		}
	}
	return SkillRequest{}, false
}

func skillNamedStored(stored []store.Skill, name string) (store.Skill, bool) {
	for _, skill := range stored {
		if skill.Name == name {
			return skill, true
		}
	}
	return store.Skill{}, false
}

func appendOnce(list []string, value string) []string {
	if slices.Contains(list, value) {
		return list
	}
	return append(list, value)
}
