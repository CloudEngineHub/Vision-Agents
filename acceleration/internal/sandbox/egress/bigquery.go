package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

const (
	// maxQueryBody is the most of a jobs.query body the proxy reads, 1 MiB, as maxGraphQLBody: an
	// unresolved GoogleSQL query «can be up to 1 MB long»
	// (https://docs.cloud.google.com/bigquery/quotas, opened 2026-10-27). A larger body is refused.
	maxQueryBody = 1 << 20
	// maxDryRunAnswer is the most of a dry run's answer the proxy reads for its statementType: the
	// answer of a SELECT's dry run is its schema and statistics, no rows.
	maxDryRunAnswer = 1 << 20
	// maxSaid is the most of a refused dry run's error.message the model gets, 300 bytes. The live
	// probe (2026-10-27T19:55Z) printed 160 bytes of each, and a DML's filled them: «Access Denied:
	// Table bigquery-public-data:samples.shakespeare: Permission bigquery.tables.updateData denied
	// on table ...». 300 keeps such a message whole, not a long query quoted back.
	maxSaid = 300
	// dryRunTimeout bounds a dry run, its answer read whole: half of the 60 s google-cloud-core
	// gives a request (google/cloud/_http/__init__.py, _DEFAULT_TIMEOUT, 2.5.1), so the query it
	// lets through has the other half.
	dryRunTimeout = 30 * time.Second
	// prettyPrintOff is the one URL query a jobs.query POST may carry: google-cloud-core adds it to
	// every request (google/cloud/_http/__init__.py:270, 2.5.1), client.query_and_wait's included.
	prettyPrintOff = "prettyPrint=false"
)

// queryKeys are the members of a jobs.query request (QueryRequest,
// https://docs.cloud.google.com/bigquery/docs/reference/rest/v2/jobs/query, «Last updated
// 2026-06-30») the proxy passes: those that pick and shape what one SELECT reads. Any other is
// refused, createSession and connectionProperties (a session, whose later queries read its
// state) and labels, reservation or jobTimeoutMs among them, as is a member added later.
var queryKeys = map[string]bool{
	"query": true, "useLegacySql": true, "maxResults": true, "timeoutMs": true, "location": true,
	"dryRun": true, "defaultDataset": true, "parameterMode": true, "queryParameters": true,
	"maximumBytesBilled": true, "useQueryCache": true, "formatOptions": true, "requestId": true,
	"jobCreationMode": true, "kind": true,
}

// statementName is a statementType as the proxy repeats it to the model: BigQuery's are upper-case
// words joined by underscores (SELECT, SCRIPT, EXPORT_DATA, CREATE_SCHEMA; live probe
// 2026-10-27T19:55Z).
var statementName = regexp.MustCompile(`^[A-Z_]{1,32}$`)

// onlyOneQuery is r's jobs.query request, when it is one the proxy reads as the host does, or why
// not. It reads the body and puts back the same bytes, so the host gets them as the sandbox sent
// them. release gives back the body's share of the budget of kept bodies; it runs once the
// request has gone to the host. Each check refuses a request the host could read another way
// than the proxy: from the URL, another media type or charset, a content coding, a member the
// proxy does not read, or a key sent twice.
func onlyOneQuery(r *http.Request, release func()) (map[string]json.RawMessage, error) {
	if r.URL.RawQuery != "" && r.URL.RawQuery != prettyPrintOff {
		return nil, errors.New("a jobs.query POST with a URL query")
	}
	// The dry run carries one Content-Type, the request every one it was sent with: a host could
	// read the body by another than the first, which Get reads.
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		return nil, errors.New("a jobs.query POST that is not application/json in UTF-8")
	}
	for _, coding := range r.Header.Values("Content-Encoding") {
		for _, token := range strings.Split(coding, ",") {
			if token = strings.TrimSpace(token); token != "" && !strings.EqualFold(token, "identity") {
				return nil, errors.New("a jobs.query POST with a content coding")
			}
		}
	}
	// A body cut short is checked as far as it came, and the host gets those bytes.
	body, _ := io.ReadAll(io.LimitReader(r.Body, maxQueryBody+1))
	keep(r, body, release)
	switch {
	case len(body) > maxQueryBody:
		return nil, errors.New("a jobs.query POST over the size the proxy reads")
	// The dry run sends the members on re-encoded, and invalid UTF-8 could be read two ways.
	case !json.Valid(body) || !utf8.Valid(body):
		return nil, errors.New("a jobs.query POST whose body is not JSON in UTF-8")
	}
	members, err := queryObject(body)
	if err != nil {
		return nil, err
	}
	var query string
	var dryRun bool
	if json.Unmarshal(members["query"], &query) != nil || query == "" {
		return nil, errors.New("a jobs.query request whose query is no string")
	}
	if raw, set := members["dryRun"]; set && json.Unmarshal(raw, &dryRun) != nil {
		return nil, errors.New("a jobs.query request whose dryRun is no bool")
	}
	return members, nil
}

// queryObject is raw's members, when it is a JSON object whose every key is one of queryKeys,
// once. It reads raw a token at a time, as object does: decoding into a map keeps the last of
// two equal keys, and a host could keep the first. raw is valid JSON (onlyOneQuery).
func queryObject(raw []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if open, _ := decoder.Token(); open != json.Delim('{') {
		return nil, errors.New("a jobs.query request that is no JSON object")
	}
	members := map[string]json.RawMessage{}
	for decoder.More() {
		key, _ := decoder.Token()
		var value json.RawMessage
		_ = decoder.Decode(&value)
		name, _ := key.(string)
		if _, twice := members[name]; twice || !queryKeys[name] {
			return nil, errors.New("a jobs.query request with a member the proxy does not read, or one twice")
		}
		members[name] = value
	}
	return members, nil
}

// selects says whether the host's dry run of the request r carries, members with dryRun true,
// says it is one SELECT, or why not. The dry run goes to r's URL with authorization, as the
// request itself would, and the host's own parser reads the SQL: BigQuery answers a dry run
// with the statement's type, SCRIPT for more than one statement, EXPORT_DATA, CREATE_SCHEMA,
// and a 403 for DML on a table the token cannot write (live probe 2026-10-27T19:55Z). Its error
// names the answer's status or type alone, never its body; a refusal's error.message, its
// token's echoes in pairs replaced by the placeholder's, is in a refusedDryRun's said alone.
// The dry run's copy and its answer take room in the budget, and selects gives all of it back when the dry run ends.
func (p *Proxy) selects(ctx context.Context, r *http.Request, t tunnel, members map[string]json.RawMessage, authorization string,
	pairs []string) error {
	room := &dryRunRoom{bodies: p.bodies, owner: t.owner, body: checkShare(r)}
	defer room.giveBack()
	members["dryRun"] = json.RawMessage("true")
	body, err := json.Marshal(members)
	if err != nil {
		return errors.New("a jobs.query request the proxy cannot encode again")
	}
	// The copy is held until the dry run ends, so it takes room at its real size before it is sent.
	if !room.take(int64(len(body))) {
		return noRoom{full: room.full, what: "copy of the body"}
	}
	ctx, cancel := context.WithTimeout(ctx, p.dryRunTimeout)
	defer cancel()
	dry, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+t.host+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		return errors.New("a jobs.query request the proxy cannot send again")
	}
	dry.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		dry.Header.Set("Authorization", authorization)
	}
	// A connection reused after a host sent more than its answer logs those bytes, as for the
	// request itself (inner).
	dry.Close = true
	response, err := timed{next: p.transport, host: t.label}.RoundTrip(dry)
	if err != nil {
		return errors.New("a jobs.query dry run that got no answer (" + errorClass(err) + ")")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(roomFor{reader: io.LimitReader(response.Body, maxDryRunAnswer), room: room})
	if none, ok := errors.AsType[noRoom](err); ok {
		return none
	}
	if response.StatusCode != http.StatusOK {
		return refusedDryRun{status: response.StatusCode, said: said(raw, pairs)}
	}
	var answer struct {
		StatementType string `json:"statementType"`
	}
	if err != nil || json.Unmarshal(raw, &answer) != nil {
		return errors.New("a jobs.query dry run whose answer is not JSON")
	}
	if answer.StatementType != "SELECT" {
		if !statementName.MatchString(answer.StatementType) {
			return errors.New("a jobs.query dry run that names no statement type")
		}
		return errors.New("a jobs.query " + answer.StatementType + ", not one SELECT")
	}
	return nil
}

// dryRunRoom is the room a SQL check's dry run takes in the budget of kept bodies, beside the share of the body the
// check read: the copy of the request the dry run sends, and the answer it reads. The check holds all of it at once,
// so it counts as one body when its sandbox holds nothing else (keptBudget.reserve).
type dryRunRoom struct {
	bodies *keptBudget
	owner  string
	// body is the share the check's body holds; taken is the room the dry run holds beside it, in one reservation
	// however many takes made it.
	body, taken int64
	// full says which limit refused the last take, the sandbox's share or the whole budget, or is roomLeft when it fit.
	full room
}

// take takes n more bytes of room, and says whether the budget had them.
func (d *dryRunRoom) take(n int64) bool {
	if d.full = d.bodies.reserve(d.owner, d.body+d.taken, n); d.full != roomLeft {
		return false
	}
	d.taken += n
	return true
}

// giveBack gives back all the room the dry run took, once the dry run is over.
func (d *dryRunRoom) giveBack() {
	d.bodies.giveBack(d.owner, d.taken)
}

// noRoom is a dry run whose copy of the body or whose answer found no room in the budget of kept bodies. full says
// which limit refused it, for the sandbox's answer.
type noRoom struct {
	full room
	what string
}

func (e noRoom) Error() string {
	return "the kept-body budget has no room for the dry run's " + e.what
}

// roomFor reads a dry run's answer and takes room for each part it reads, so a small answer takes little room.
type roomFor struct {
	reader io.Reader
	room   *dryRunRoom
}

func (f roomFor) Read(p []byte) (int, error) {
	n, err := f.reader.Read(p)
	if n > 0 && !f.room.take(int64(n)) {
		return 0, noRoom{full: f.room.full, what: "answer"}
	}
	return n, err
}

// refusedDryRun is a dry run BigQuery did not answer 200. Its Error names the status alone, for
// the log; said, which may quote the SQL, goes to the model alone.
type refusedDryRun struct {
	status int
	said   string
}

func (e refusedDryRun) Error() string {
	return "a jobs.query dry run answered " + strconv.Itoa(e.status)
}

// said is the error.message of BigQuery's answer raw ({"error":{"message":...}}, live probe
// 2026-10-27T19:55Z), the token's echoes in pairs replaced, cut to maxSaid bytes at a
// character's start: the model learns why its SQL was refused.
func said(raw []byte, pairs []string) string {
	var answer struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &answer) != nil {
		return ""
	}
	message := strings.NewReplacer(pairs...).Replace(answer.Error.Message)
	if len(message) <= maxSaid {
		return message
	}
	return quote.CutAtRune(message, maxSaid)
}
