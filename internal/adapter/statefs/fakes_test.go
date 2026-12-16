package statefs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// fakeStatefs is a statefs directory and member behind one httptest
// server, for the real client path. Like the real directory it keeps
// display names unique and finds by substring; like a member it stamps
// _by on every appended row.
type fakeStatefs struct {
	server *httptest.Server
	stamp  string // the _by of appended rows
	user   string // the identity an enrollment token is for

	mu                sync.Mutex
	names             map[string]string // id → display name
	owners            map[string]string // id → owning membership ("" = someone else's, or the tenant's)
	membership        string            // the bridge's membership: the owner of what it creates
	rows              map[string][]types.Record
	deny              map[string]bool // id → tickets refused
	unpinned          map[string]bool // id → the directory answers 404 namespace not pinned
	tickets           bool            // the directory mints tickets (else 404)
	events            bool            // the member serves the live tail
	enrolls           []map[string]any
	appendEr          int    // answer this HTTP code to appends (0: ok)
	appendSays        string // the body of that answer
	findCode          int    // answer this HTTP code to finds
	tickCode          int    // answer this HTTP code to tickets (overrides deny)
	routeErr          map[string]int
	changed           chan struct{}
	hideFinds         int // the next n finds answer nothing
	findFailAfterHide bool
	createCode        int
	stringify         bool // answer content as JSON text, as the member's read path does
}

func newFakeStatefs(t *testing.T) *fakeStatefs {
	t.Helper()
	f := &fakeStatefs{
		stamp: "slack-gateway", user: "slack-gateway",
		membership: "m-bridge", owners: map[string]string{},
		names: map[string]string{}, rows: map[string][]types.Record{}, deny: map[string]bool{}, unpinned: map[string]bool{},
		routeErr: map[string]int{}, changed: make(chan struct{}),
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeStatefs) client() *client.Client {
	return client.New(f.server.URL, "", f.server.Client())
}

// tailClient is a client with no timeout, for the live tail.
func (f *fakeStatefs) tailClient() *client.Client {
	return client.New(f.server.URL, "", &http.Client{})
}

// add makes a namespace with a display name, owned by someone else.
func (f *fakeStatefs) add(name string) string { return f.addOwned(name, "") }

// addOwned makes a namespace with a display name and an owning
// membership.
func (f *fakeStatefs) addOwned(name, owner string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("ns-%04d", len(f.names)+1)
	f.names[id] = name
	f.owners[id] = owner
	f.rows[id] = nil
	return id
}

func (f *fakeStatefs) idOf(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, n := range f.names {
		if n == name {
			return id
		}
	}
	return ""
}

func (f *fakeStatefs) push(id string, recs ...types.Record) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[id] = append(f.rows[id], recs...)
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeStatefs) stored(id string) []types.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]types.Record(nil), f.rows[id]...)
}

func (f *fakeStatefs) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/api/v1/cluster/namespaces" && r.Method == http.MethodGet:
		f.find(w, r)
	case path == "/api/v1/cluster/namespaces" && r.Method == http.MethodPost:
		f.create(w, r)
	case strings.HasPrefix(path, "/api/v1/cluster/route/"):
		f.route(w, strings.TrimPrefix(path, "/api/v1/cluster/route/"))
	case path == "/auth/ticket":
		f.ticket(w, r)
	case strings.HasPrefix(path, "/api/v1/state/") && strings.HasSuffix(path, "/events"):
		f.tail(w, r, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/state/"), "/events"))
	case strings.HasPrefix(path, "/api/v1/state/") && r.Method == http.MethodGet:
		f.read(w, r, strings.TrimPrefix(path, "/api/v1/state/"))
	case strings.HasPrefix(path, "/api/v1/state/") && r.Method == http.MethodPost:
		f.append(w, r, strings.TrimPrefix(path, "/api/v1/state/"))
	case path == "/auth/enroll":
		f.enroll(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeStatefs) find(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findCode != 0 {
		http.Error(w, "find refused", f.findCode)
		return
	}
	if f.hideFinds > 0 {
		f.hideFinds--
		if f.hideFinds == 0 && f.findFailAfterHide {
			f.findCode = 500
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"namespaces": []any{}})
		return
	}
	// Like the directory: a substring match, one page of limit rows from
	// offset (no limit: everything), narrowed by owner when it is named.
	qs := r.URL.Query()
	q := strings.ToLower(qs.Get("q"))
	limit, _ := strconv.Atoi(qs.Get("limit"))
	offset, _ := strconv.Atoi(qs.Get("offset"))
	owner := qs.Get("owner")
	var ids []string
	for id, name := range f.names {
		if strings.Contains(strings.ToLower(name), q) && (owner == "" || f.owners[id] == owner) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	ids = ids[min(offset, len(ids)):]
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	out := []client.NamespaceMeta{}
	for _, id := range ids {
		out = append(out, client.NamespaceMeta{Namespace: id, DisplayName: f.names[id], OwnerMembershipID: f.owners[id]})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"namespaces": out})
}

func (f *fakeStatefs) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DisplayName string `json:"display_name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	if f.createCode != 0 {
		f.mu.Unlock()
		http.Error(w, "create refused", f.createCode)
		return
	}
	for _, n := range f.names {
		if n == req.DisplayName {
			f.mu.Unlock()
			http.Error(w, "display name taken", http.StatusConflict)
			return
		}
	}
	owner := f.membership
	f.mu.Unlock()
	id := f.addOwned(req.DisplayName, owner)
	_ = json.NewEncoder(w).Encode(client.CreatedNamespace{Namespace: id, DisplayName: req.DisplayName})
}

func (f *fakeStatefs) route(w http.ResponseWriter, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if code := f.routeErr[id]; code != 0 {
		http.Error(w, "route refused", code)
		return
	}
	if _, ok := f.names[id]; !ok {
		http.Error(w, "no such namespace", http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"namespace": id, "node_id": "g1", "base_url": f.server.URL,
		"primary": map[string]string{"base_url": f.server.URL},
	})
}

func (f *fakeStatefs) ticket(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tickCode != 0 {
		http.Error(w, "ticket", f.tickCode)
		return
	}
	if !f.tickets {
		writeErr(w, http.StatusNotFound, "ticket minting not enabled")
		return
	}
	if _, known := f.names[r.URL.Query().Get("ns")]; f.unpinned[r.URL.Query().Get("ns")] || !known {
		writeErr(w, http.StatusNotFound, "namespace not pinned")
		return
	}
	if f.deny[r.URL.Query().Get("ns")+"|"+r.URL.Query().Get("verbs")] {
		http.Error(w, "no grant", http.StatusForbidden)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ticket": "", "exp": time.Now().Add(time.Minute).Unix()})
}

func (f *fakeStatefs) read(w http.ResponseWriter, r *http.Request, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows, ok := f.rows[id]
	if !ok {
		http.Error(w, "no such namespace", http.StatusNotFound)
		return
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	end := min(offset+limit, len(rows))
	var page []types.Record
	if offset < len(rows) {
		page = rows[offset:end]
	}
	// The member's read path returns nested values as JSON text.
	out := make([]types.Record, len(page))
	for i, rec := range page {
		cp := types.Record{}
		for k, v := range rec {
			cp[k] = v
		}
		if c, ok := rec["content"].(map[string]any); ok && f.stringify {
			b, _ := json.Marshal(c)
			cp["content"] = string(b)
		}
		out[i] = cp
	}
	_ = json.NewEncoder(w).Encode(types.ReadResult{Records: out, TotalRows: int64(len(rows)), HasMore: end < len(rows), NextOffset: int64(end)})
}

func (f *fakeStatefs) append(w http.ResponseWriter, r *http.Request, id string) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	if f.appendEr != 0 {
		code := f.appendEr
		f.mu.Unlock()
		http.Error(w, cmp.Or(f.appendSays, "append refused"), code)
		return
	}
	if _, ok := f.rows[id]; !ok {
		f.mu.Unlock()
		http.Error(w, "no such namespace", http.StatusNotFound)
		return
	}
	f.mu.Unlock()

	var recs []types.Record
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	_ = dec.Decode(&recs)
	for _, rec := range recs {
		rec["_by"] = f.stamp
	}
	f.mu.Lock()
	start := len(f.rows[id])
	f.mu.Unlock()
	f.push(id, recs...)
	_ = json.NewEncoder(w).Encode(types.AppendResult{Namespace: id, RowStart: int64(start), RowEnd: int64(start + len(recs) - 1), RowCount: len(recs)})
}

// tail serves the live tail: one frame of the rows past from, once there
// are any.
func (f *fakeStatefs) tail(w http.ResponseWriter, r *http.Request, id string) {
	f.mu.Lock()
	on := f.events
	f.mu.Unlock()
	if !on {
		http.NotFound(w, r)
		return
	}
	from, _ := strconv.Atoi(r.URL.Query().Get("from"))
	w.Header().Set("Content-Type", "text/event-stream")
	for {
		f.mu.Lock()
		rows, ch := f.rows[id], f.changed
		f.mu.Unlock()
		if len(rows) > from {
			b, _ := json.Marshal(map[string]any{"offset": from, "records": rows[from:]})
			_, _ = fmt.Fprintf(w, "id: %d\nevent: rows\ndata: %s\n\n", len(rows), b)
			w.(http.Flusher).Flush()
			return
		}
		select {
		case <-ch:
		case <-r.Context().Done():
			return
		}
	}
}

func (f *fakeStatefs) enroll(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	f.enrolls = append(f.enrolls, req)
	n := 0
	for _, e := range f.enrolls {
		if e["token"] == req["token"] {
			n++
		}
	}
	f.mu.Unlock()
	if req["token"] != "en_good" || n > 1 {
		http.Error(w, "invalid, expired, or used enrollment token", http.StatusUnauthorized)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"authenticator": map[string]any{
		"username": f.user, "kind": "public_key", "label": req["label"], "caps": req["caps"],
	}})
}

// writeErr answers as statefs's writeError does: {"error": msg}.
func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// loaded is every row of a journal, read at once (tests only: the bridge
// streams them, core.LoadState).
type loaded struct{ Entries []core.JournalEntry }

func loadAll(j *Journal) (loaded, error) {
	var st loaded
	err := j.Load(context.Background(), func(e core.JournalEntry) error {
		st.Entries = append(st.Entries, e)
		return nil
	})
	return st, err
}
