// Package permission decides what an end user's device may do with sessions, turns and agents.
package permission

import (
	"strconv"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// Name is one permission, written as resource.verb, for example session.voice.
type Name string

const (
	SessionCreate     Name = "session.create"
	SessionRead       Name = "session.read"
	SessionList       Name = "session.list"
	SessionUpdate     Name = "session.update"
	SessionStop       Name = "session.stop"
	SessionDelete     Name = "session.delete"
	SessionVoice      Name = "session.voice"
	SessionVideo      Name = "session.video"
	SessionMemory     Name = "session.memory"
	SessionIncognito  Name = "session.incognito"
	SessionNavigate   Name = "session.navigate"
	SessionConnectors Name = "session.connectors"
	SessionTools      Name = "session.tools"
	ToolApprove       Name = "tool.approve"
	TurnCreate        Name = "turn.create"
	TurnRewrite       Name = "turn.rewrite"
	TurnSettings      Name = "turn.settings"
	TurnFiles         Name = "turn.files"
	TaskRead          Name = "task.read"
	TaskManage        Name = "task.manage"
	SearchRun         Name = "search.run"
	SandboxRun        Name = "sandbox.run"
	ImageGenerate     Name = "image.generate"
	AgentDelegate     Name = "agent.delegate"
)

// All lists every permission, in the order they are declared. The server gets exactly this list, so a name
// missing here is a permission it loses. TestAllListsEveryDeclaredName fails when one is missing.
var All = []Name{
	SessionCreate, SessionRead, SessionList, SessionUpdate, SessionStop, SessionDelete,
	SessionVoice, SessionVideo, SessionMemory, SessionIncognito, SessionNavigate,
	SessionConnectors, SessionTools, ToolApprove, TurnCreate, TurnRewrite, TurnSettings, TurnFiles,
	TaskRead, TaskManage, SearchRun, SandboxRun, ImageGenerate, AgentDelegate,
}

// permissions is what one caller kind may do.
type permissions struct {
	names map[Name]bool
}

func of(names ...Name) permissions {
	set := make(map[Name]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return permissions{names: set}
}

// userPermissions names each permission and does not use All. A new permission stays denied to a signed-in user
// until someone adds it here. TestEveryKindDecidesEveryPermission fails until someone decides.
var userPermissions = of(
	SessionCreate, SessionRead, SessionList, SessionUpdate, SessionStop, SessionDelete,
	SessionVoice, SessionVideo, SessionMemory, SessionIncognito, SessionNavigate,
	SessionConnectors, SessionTools, ToolApprove, TurnCreate, TurnRewrite, TurnSettings, TurnFiles,
	TaskRead, TaskManage, SearchRun, SandboxRun, ImageGenerate, AgentDelegate,
)

// guestPermissions is written out for the same reason: a new permission is denied to a guest until someone grants it.
// A guest may talk to the agent by voice: a guest is someone who tries the agent before signing up.
var guestPermissions = of(SessionCreate, SessionRead, SessionList, SessionStop, SessionVoice, TurnCreate)

// permissionsByCallerKind is the only place that gives permissions. A caller kind that is not here
// gets nothing.
var permissionsByCallerKind = map[auth.Kind]permissions{
	// The server gets every permission in All. TestAllListsEveryDeclaredName keeps All complete.
	auth.KindServer:        of(All...),
	auth.KindAuthenticated: userPermissions,
	auth.KindGuest:         guestPermissions,
	// The app chose to let anonymous devices in, so they get the guest permissions.
	auth.KindAnonymous: guestPermissions,
}

// Set holds what one caller can do. The empty Set can do nothing.
type Set struct {
	callerKind  auth.Kind
	permissions permissions
}

// For returns the Set of a caller. The router mints a guest with a token of kind authenticated, so
// For reads caller.Guest to give it the guest permissions.
func For(kind auth.Kind, caller routing.Caller) Set {
	callerKind := kind
	switch {
	case caller.ServerSide:
		callerKind = auth.KindServer
	case caller.Guest && kind == auth.KindAuthenticated:
		callerKind = auth.KindGuest
	}
	granted, known := permissionsByCallerKind[callerKind]
	if !known {
		callerKind = ""
	}
	return Set{callerKind: callerKind, permissions: granted}
}

// CallerKind is the caller kind whose permissions the Set holds, or empty for an unknown kind.
// Metrics label a caller with it, so a minted guest counts as a guest.
func (s Set) CallerKind() auth.Kind {
	return s.callerKind
}

// Can reports whether the caller has the permission.
func (s Set) Can(name Name) bool {
	return s.permissions.names[name]
}

// Missing returns the permissions of need that the caller does not have, or nil.
func (s Set) Missing(need []Name) []Name {
	var missing []Name
	for _, name := range need {
		if !s.Can(name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// DeniedError is a refusal for permissions the caller does not have.
type DeniedError struct {
	// Kind is the caller kind (Set.CallerKind), so the message can say who may not.
	Kind    auth.Kind
	Missing []Name
}

func (e *DeniedError) Error() string {
	quoted := make([]string, len(e.Missing))
	for i, name := range e.Missing {
		quoted[i] = strconv.Quote(string(name))
	}
	return "the permissions of " + deniedCaller(e.Kind) + " do not include " + strings.Join(quoted, ", ") +
		": sign the user in, or send the request from your server"
}

// deniedCaller names who was refused. Signing in gives every permission, so the message can
// always tell the caller to do that.
func deniedCaller(kind auth.Kind) string {
	switch kind {
	case auth.KindGuest:
		return "a guest"
	case auth.KindAnonymous:
		return "an anonymous user"
	default:
		return "this user"
	}
}

// The router checks these operations by id outside Huma: two sockets are served by hand, and each frame of
// the events socket uses the id of the HTTP operation that does the same. The declarations and the checks
// use the same constants.
const (
	WatchSession                   = "watchSession"
	OpenSocketSession              = "openSocketSession"
	AnswerConversationToolApproval = "answerConversationToolApproval"
	CreateResponse                 = "createResponse"
	StopSession                    = "stopSession"
)

// Operations lists the permissions a device needs for each client-accessible operation. The
// device must have all of them. An operation that is not here is refused to every device.
// createGuestUser and getPrices are open to every device, so they need none.
var Operations = map[string][]Name{
	"createSession":                {SessionCreate},
	OpenSocketSession:              {SessionCreate, SessionVoice},
	"forkSession":                  {SessionCreate, SessionRead},
	"resumeSession":                {SessionRead, TurnCreate},
	"getSession":                   {SessionRead},
	WatchSession:                   {SessionRead},
	"querySessions":                {SessionList},
	"updateSession":                {SessionUpdate},
	StopSession:                    {SessionStop},
	"deleteSession":                {SessionDelete},
	"startSessionVoice":            {SessionUpdate, SessionVoice},
	"stopSessionVoice":             {SessionUpdate},
	"addSessionTools":              {SessionTools},
	"removeSessionTool":            {SessionTools},
	AnswerConversationToolApproval: {ToolApprove},
	CreateResponse:                 {TurnCreate},
	"activateResponse":             {TurnRewrite},
	"rewindSession":                {TurnRewrite},
	"listResponses":                {SessionRead},
	"getResponseBranch":            {SessionRead},
	"listResponseSiblings":         {SessionRead},
	"listResponseItems":            {SessionRead},
	"listUserMemories":             {SessionMemory},
	"listSessionMemories":          {SessionMemory},
	"listScheduledTasks":           {TaskRead},
	"getScheduledTask":             {TaskRead},
	"listScheduledTaskRuns":        {TaskRead},
	"updateScheduledTask":          {TaskManage},
	"deleteScheduledTask":          {TaskManage},
	"pauseScheduledTask":           {TaskManage},
	"resumeScheduledTask":          {TaskManage},
	"createGuestUser":              {},
	"getPrices":                    {},
	"search":                       {SearchRun},
}

// ReplaceResponse is createResponse with replaces, which regenerates or edits an earlier response.
// Only the body tells it apart, so its handler asks for it.
const ReplaceResponse = "createResponse.replaces"

// ResponseVideos is createResponse with videos. Its handler asks for it, since only the body tells it apart.
const ResponseVideos = "createResponse.videos"

// ResponseAudio is createResponse with a voice note. Its handler asks for it, since only the body tells it apart.
const ResponseAudio = "createResponse.audio"

// ResponseSettings is createResponse with max_output_tokens or reasoning_effort. Its handler asks for it, since only
// the body tells it apart.
const ResponseSettings = "createResponse.settings"

// ResponseFiles is createResponse with files. Its handler asks for it, since only the body tells it apart.
const ResponseFiles = "createResponse.files"

// Variants lists the permissions that only the request body shows, such as a clip (session.video) or a
// voice note (session.voice).
var Variants = map[string][]Name{
	// Regenerating or editing a response rewrites the conversation.
	ReplaceResponse: {TurnRewrite},
	// A clip's frames show the agent what a camera saw.
	ResponseVideos: {SessionVideo},
	// The router pays to transcribe a voice note.
	ResponseAudio: {SessionVoice},
	// A larger output budget or a longer think raises what one turn costs the app.
	ResponseSettings: {TurnSettings},
	// The router pays to read a file, and it stays in the context of every later turn.
	ResponseFiles: {TurnFiles},
}
