package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// errNoAudit is what the audit paths say on a deployment without a database. The log is
// rows; there is nothing to serve without somewhere to keep them.
var errNoAudit = notConfigured("audit", "this deployment cannot store the audit log")

// AuditChange is one field that moved.
type AuditChange struct {
	Field  string `json:"field" doc:"The name of the field in the schema of the resource."`
	Before any    `json:"before,omitempty" doc:"The value before the change, in the format of the resource. It is absent if the field had no value, for example in a created resource."`
	After  any    `json:"after,omitempty" doc:"The value after the change, in the format of the resource. It is absent if the field has no value, for example in a deleted resource."`
}

func (*AuditChange) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A field that changed, with its value before and after the change."
	return schema
}

// AuditEntry is one change somebody made to the app's configuration.
type AuditEntry struct {
	ID           string            `json:"id"`
	ResourceType AuditResourceType `json:"resource_type"`
	ResourceID   string            `json:"resource_id" doc:"The ID of the resource. The resource can be deleted after the change."`
	ResourceName string            `json:"resource_name,omitempty" doc:"The name of the resource at the time of the change, for a resource that has a name."`
	AgentID      string            `json:"agent_id,omitempty" doc:"The ID of the agent config that the change applies to, or that the resource belongs to. It is absent for a resource that belongs to no agent, for example a router config."`
	Action       AuditAction       `json:"action"`
	Source       AuditSource       `json:"source"`
	ActorID      string            `json:"actor_id,omitempty" doc:"The ID of the person who made the change, from the X-Stream-Actor-Id header of a server-side request. For a change through the management API, it is the actor_id claim of the management JWT. It is absent if the request did not set it."`
	ActorName    string            `json:"actor_name,omitempty" doc:"The name of the person who made the change, from the X-Stream-Actor-Name header of a server-side request. For a change through the management API, it is the actor_name claim of the management JWT."`
	RequestID    string            `json:"request_id,omitempty" doc:"The X-Request-Id of the request that made the change."`
	Changes      []AuditChange     `json:"changes" nullable:"false" doc:"The fields that changed. A synced entry can have no changes."`
	CreatedAt    time.Time         `json:"created_at"`
}

func (*AuditEntry) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A change to the configuration of the app: what changed, who changed it, from which " +
		"client, and the values before and after the change."
	return schema
}

// AuditResourceType is what a change was made to.
type AuditResourceType string

func (AuditResourceType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "AuditResourceType",
		"The kind of resource that changed. "+
			"With price_list or organization, the price list or an organization of the deployment changed. "+
			"An app never gets entries of these kinds. "+
			"With end_user, the router removed the ID of an end user from the usage records. The resource ID is the new ID. "+
			"With limit, a spend limit of the organization changed. The resource ID is the ID of the limit, "+
			"reset:<id> for a reset or grant:<id> for a grant. "+
			"With provider_key, a key of the app for its own account at a vendor changed. The resource ID is "+
			"<provider>/<region>. The changes show only the last four characters of the key.",
		store.AuditAgentConfig, store.AuditSkill, store.AuditKnowledge, store.AuditKnowledgeURL,
		store.AuditRouterConfig, store.AuditPlugin, store.AuditPolicy, store.AuditResourcePriceList,
		store.AuditEndUser, store.AuditSpendLimit, store.AuditProviderKey, store.AuditOrganization, store.AuditApp)
}

// AuditAction is what happened to it.
type AuditAction string

func (AuditAction) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "AuditAction",
		"What happened to the resource. With created, updated or deleted, one request changed the resource. With synced, POST /v1/agents/sync wrote an agent directory. "+
			"A later sync with check_changes compares the changes after this entry with the directory.",
		store.AuditCreated, store.AuditUpdated, store.AuditDeleted, store.AuditSynced)
}

// AuditSource is which client made the change.
type AuditSource string

func (AuditSource) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "AuditSource",
		"The client that made the change, from the X-Stream-Client header of a server-side request. "+
			"With api, the request set api, or did not set a known client. "+
			"With manage, the change came from the management API. A header cannot set manage.",
		store.AuditSourceDashboard, store.AuditSourceCLI, store.AuditSourceSDK, store.AuditSourceAPI,
		store.AuditSourceManage)
}

// AuditQuery is which of the app's changes to list.
type AuditQuery struct {
	Filter *AuditFilter `json:"filter,omitempty"`
	Limit  int          `json:"limit,omitempty" minimum:"1" maximum:"200" doc:"The maximum number of entries on the page. Defaults to 25."`
	Cursor string       `json:"cursor,omitempty" doc:"The next_cursor of the previous page. Set the same filter as for the previous page. By default, the response is the first page."`
}

func (*AuditQuery) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

// AuditFilter narrows an audit query. Fields are ANDed.
type AuditFilter struct {
	ResourceType *AuditResourceType `json:"resource_type,omitempty"`
	ResourceID   *string            `json:"resource_id,omitempty" doc:"Only the changes of the resource with this ID."`
	AgentID      *string            `json:"agent_id,omitempty" doc:"Only the changes of the agent config with this ID, of its skills and of its knowledge."`
	Source       *AuditSource       `json:"source,omitempty"`
	Action       *AuditAction       `json:"action,omitempty"`
}

func (*AuditFilter) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The changes to list. An entry must match all fields that you set. The filter must not have other fields."
	schema.AdditionalProperties = false
	return schema
}

// AuditPage is a page of changes.
type AuditPage struct {
	Items      []AuditEntry `json:"items" nullable:"false"`
	HasMore    bool         `json:"has_more"`
	NextCursor *string      `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor, with the same filter. It is absent on the last page."`
}

// AgentChanges is what was changed about an agent since the last sync of its directory.
type AgentChanges struct {
	Items []AuditEntry `json:"items" nullable:"false" doc:"The changes to the agent config, its skills and its knowledge after the last sync, newest first. The list has the 200 newest changes or fewer."`
	// LastChange is what a sync hands back as base_change to say it has seen these.
	LastChange *string    `json:"last_change,omitempty" doc:"The ID of the newest change. If you set it as base_change in a sync, the sync does not fail with unsynced_changes for these changes."`
	SyncedAt   *time.Time `json:"synced_at,omitempty" doc:"The time of the last sync of the agent. It is absent if no sync wrote the agent."`
}

func (*AgentChanges) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The changes to an agent after the last sync of its directory."
	return schema
}

type queryAuditRequest struct {
	Body *AuditQuery
}

type queryAuditResponse struct {
	Body AuditPage
}

type agentChangesRequest struct {
	Id string `path:"id" doc:"The ID of the agent config."`
}

type agentChangesResponse struct {
	Body AgentChanges
}

// registerAudit declares the two ways the log is read: the whole of it, filtered, and one
// agent's unsynced changes, which is the question a sync asks.
//
// Both are server-side only. The log says who in the customer's organization changed what,
// which is the app's business and never an end user's.
func (s *Server) registerAudit(route *apirouting.Router) {
	route.Post("/audit/query", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "queryAudit",
		Summary:     "List the changes to the app configuration",
		Description: "Lists the changes to the configuration of the app, newest first, for example to agent configs, " +
			"skills, knowledge, router configs and policies. Each entry shows the resource, the person who made the change, " +
			"the client, and the values before and after the change. The router does not delete the entries of a deleted resource from the log. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of changes"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.queryAudit))
	route.Get("/agents/configs/{id}/changes", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getAgentChanges",
		Summary:     "List the changes after the last sync",
		Description: "Lists the changes to an agent config, its skills and its knowledge after the last sync of its " +
			"directory, newest first. A sync with check_changes fails with a 409 unsynced_changes if it would " +
			"replace one of these changes. To continue, sync again with base_change set to last_change. " +
			"If the agent config does not exist, the response is a 404. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The changes after the last sync"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getAgentChanges))
}

// queryAudit lists the customer's changes, a page at a time.
func (s *Server) queryAudit(ctx context.Context, request *queryAuditRequest) (*queryAuditResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoAudit
	}

	var sent AuditQuery
	if request.Body != nil {
		sent = *request.Body
	}
	cursor, err := decodeCursor[store.AuditPosition](&sent.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	filter := store.AuditEntryFilter{Limit: sent.Limit, After: cursor}
	if sent.Filter != nil {
		filter.ResourceType = value((*string)(sent.Filter.ResourceType))
		filter.ResourceID = value(sent.Filter.ResourceID)
		filter.AgentID = value(sent.Filter.AgentID)
		filter.Source = value((*string)(sent.Filter.Source))
		if action := value((*string)(sent.Filter.Action)); action != "" {
			filter.Actions = []string{action}
		}
	}

	found, err := s.store.AuditEntries.Select(ctx, customerID, filter)
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.AuditEntryLimit(sent.Limit))
	listed := AuditPage{Items: toAuditEntries(kept), HasMore: more}
	if more {
		last := kept[len(kept)-1]
		listed.NextCursor = encodeCursor(store.AuditPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &queryAuditResponse{Body: listed}, nil
}

// getAgentChanges lists what was changed about an agent since its directory was last
// synced, which is what a sync refused for them is asking about.
func (s *Server) getAgentChanges(ctx context.Context, request *agentChangesRequest) (*agentChangesResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoAudit
	}
	config, err := s.store.AgentConfigs.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoAgentConfig, agentConfigNotFound(request.Id))
	}

	changes, syncedAt, err := s.unsyncedChanges(ctx, customerID, config.ID, "")
	if err != nil {
		return nil, err
	}
	answer := AgentChanges{Items: toAuditEntries(changes)}
	if !syncedAt.IsZero() {
		answer.SyncedAt = &syncedAt
	}
	if len(changes) > 0 {
		answer.LastChange = &changes[0].ID
	}
	return &agentChangesResponse{Body: answer}, nil
}

// unsyncedChanges reads what was changed about an agent that the last sync of its directory
// did not make, newest first, along with when that sync was.
//
// base is a change the caller says it has already seen: everything up to and including it
// is left out, which is how a caller that was shown the changes and chose what to do about
// them gets its next sync through. An id the customer does not hold is ignored rather than
// refused, because the only thing it can mean is a client holding an entry from somewhere
// else, and that is not a reason to refuse a sync.
func (s *Server) unsyncedChanges(ctx context.Context, customerID, configID, base string) ([]store.AuditEntry, time.Time, error) {
	since := time.Time{}
	synced, found, err := s.store.AuditEntries.Latest(ctx, customerID, store.AuditEntryFilter{
		AgentID: configID, Actions: []string{store.AuditSynced},
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	if found {
		since = synced.CreatedAt
	}
	syncedAt := since

	if base != "" {
		acknowledged, found, err := s.store.AuditEntries.Get(ctx, customerID, base)
		if err != nil {
			return nil, time.Time{}, err
		}
		if found && acknowledged.CreatedAt.After(since) {
			since = acknowledged.CreatedAt
		}
	}

	changes, err := s.store.AuditEntries.Select(ctx, customerID, store.AuditEntryFilter{
		AgentID: configID,
		Actions: []string{store.AuditCreated, store.AuditUpdated, store.AuditDeleted},
		Since:   since,
		Limit:   maxAuditEntryPage,
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	kept, _ := page(changes, maxAuditEntryPage)
	return kept, syncedAt, nil
}

// maxAuditEntryPage is store.AuditEntryLimit's ceiling, which the changes list asks for
// outright: a person deciding what to do about their edits wants all of them, and an agent
// edited 200 times since its last sync has a bigger problem than a truncated list.
const maxAuditEntryPage = 200

func toAuditEntries(rows []store.AuditEntry) []AuditEntry {
	listed := make([]AuditEntry, 0, len(rows))
	for _, row := range rows {
		entry := AuditEntry{
			ID: row.ID, ResourceType: AuditResourceType(row.ResourceType), ResourceID: row.ResourceID,
			ResourceName: row.ResourceName, AgentID: row.AgentID, Action: AuditAction(row.Action),
			Source: AuditSource(row.Source), ActorID: row.ActorID, ActorName: row.ActorName,
			RequestID: row.RequestID, Changes: make([]AuditChange, 0, len(row.Changes)),
			CreatedAt: row.CreatedAt,
		}
		for _, change := range row.Changes {
			entry.Changes = append(entry.Changes, AuditChange{
				Field: change.Field, Before: change.Before, After: change.After,
			})
		}
		listed = append(listed, entry)
	}
	return listed
}

// auditRecord is one change, as the handler that made it describes it.
type auditRecord struct {
	ResourceType string
	ResourceID   string
	ResourceName string
	// AgentID is the agent the change was to or under. A change to an agent config leaves
	// it empty and it is filled in from ResourceID, so the agent's own history and its
	// skills' are one index seek.
	AgentID string
	Action  string
	Changes []store.AuditChange
}

// audit writes down a change somebody made, with who they were and which client they used.
//
// A failure is logged rather than returned, the way recordUser's is: the change the caller
// asked for has already been made, and refusing to report a write that happened would be
// the wrong trade. For the same reason the row is written detached: nothing writes a row lost
// to a caller who hung up once the change was made (AI-2163). A record with no changes writes
// nothing: a save that moved nothing is not a change, and a log full of them is a log nobody
// reads.
func (s *Server) audit(ctx context.Context, record auditRecord) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return
	}
	s.auditAs(ctx, customerID, record)
}

// auditWriteTimeout bounds the write of one audit row, which runs after the change it records
// committed and must outlive a caller that hung up. database/sql waits for a free pool
// connection without a limit, so a row detached from its request is bounded here, as the
// resolver bounds its own (resolver.auditWriteTimeout) on the same table.
const auditWriteTimeout = 5 * time.Second

// detachedWrite is ctx without its cancellation, bounded by auditWriteTimeout.
func detachedWrite(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
}

// auditAs is audit under customerID, for a change no customer's own request made, as staff's
// through the management API.
func (s *Server) auditAs(ctx context.Context, customerID string, record auditRecord) {
	if s.store == nil || (customerID == "" && !store.IsDeploymentAuditResource(record.ResourceType)) || (len(record.Changes) == 0 && record.Action != store.AuditSynced) {
		return
	}
	agentID := record.AgentID
	if agentID == "" && record.ResourceType == store.AuditAgentConfig {
		agentID = record.ResourceID
	}
	actor := ActorFrom(ctx)
	entry := store.AuditEntry{
		CustomerID: customerID, ResourceType: record.ResourceType, ResourceID: record.ResourceID,
		ResourceName: record.ResourceName, AgentID: agentID, Action: record.Action,
		Source: actor.Source, ActorID: actor.ID, ActorName: actor.Name,
		RequestID: RequestIDFrom(ctx), Changes: record.Changes,
	}
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	if err := s.store.AuditEntries.Insert(ctx, &entry); err != nil {
		s.logger.Error("could not record a configuration change",
			"app_id", customerID, "resource", record.ResourceType, "id", record.ResourceID,
			"error", err)
	}
}

// auditBookkeeping is what no diff reports: the fields the router writes itself. Nobody
// changed them, and a log saying updated_at moved on every save is a log with the change
// buried in it.
var auditBookkeeping = []string{"id", "created_at", "updated_at", "sync_hash"}

// auditDiff is the fields that moved between two renderings of a resource.
//
// It compares the API's own shape of the thing rather than the stored row, so what a change
// names is what a client reads the resource by: `tools`, not `tool_groups`. A field
// absent from one side and present on the other has moved, which is what makes a create
// every field at once and a delete every field back to nothing.
func auditDiff(before, after any) []store.AuditChange {
	was := auditFields(before)
	now := auditFields(after)

	fields := make([]string, 0, len(was)+len(now))
	for field := range was {
		fields = append(fields, field)
	}
	for field := range now {
		if _, named := was[field]; !named {
			fields = append(fields, field)
		}
	}
	slices.Sort(fields)

	changes := make([]store.AuditChange, 0, len(fields))
	for _, field := range fields {
		if slices.Contains(auditBookkeeping, field) {
			continue
		}
		left, had := was[field]
		right, has := now[field]
		if had == has && string(left) == string(right) {
			continue
		}
		change := store.AuditChange{Field: field}
		if had {
			change.Before = auditValue(left)
		}
		if has {
			change.After = auditValue(right)
		}
		changes = append(changes, change)
	}
	return changes
}

// auditFields renders a resource as its JSON object, which is the one description of it
// both halves of a diff can be read from. A value that will not marshal is no fields,
// which makes the diff empty rather than wrong.
func auditFields(resource any) map[string]json.RawMessage {
	if resource == nil {
		return nil
	}
	raw, err := json.Marshal(resource)
	if err != nil {
		return nil
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil
	}
	return fields
}

// auditValue reads a field back into the value a client is handed, so a change carries the
// field in the shape the resource itself has it rather than as a quoted blob of JSON.
func auditValue(raw json.RawMessage) any {
	var held any
	if err := json.Unmarshal(raw, &held); err != nil {
		return string(raw)
	}
	return held
}

// toAuditFields is which fields a diff touched, for a caller deciding whether two changes
// are about the same thing.
func toAuditFields(changes []store.AuditChange) []string {
	fields := make([]string, 0, len(changes))
	for _, change := range changes {
		fields = append(fields, change.Field)
	}
	return fields
}
