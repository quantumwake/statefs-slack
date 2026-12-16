package statefs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// ConversationsConfig configures Conversations.
type ConversationsConfig struct {
	// Tail is a statefs client for the live tail. Its HTTP client must have
	// no overall timeout, because a tail stays open for minutes. nil
	// means no doorbell: Wait polls.
	Tail *client.Client
	// PollInterval is how long Wait sleeps when there is no doorbell
	// (SPEC §4.2: 2 seconds).
	PollInterval time.Duration
	// OnBadRow is told about each row that did not decode.
	OnBadRow func()
	// Sync asks for sync durability on each append.
	Sync bool
	// PageRows bounds how many rows one scan request asks for (default 500).
	PageRows int
}

// Conversations implements core.Conversations on the statefs client.
type Conversations struct {
	c   *client.Client
	cfg ConversationsConfig

	seq atomic.Int64 // the seq of the next row written

	mu       sync.Mutex
	apps     map[string]*client.Appender
	noEvents bool // the member does not serve the live tail
}

// NewConversations builds Conversations on a statefs client.
func NewConversations(c *client.Client, cfg ConversationsConfig) *Conversations {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.PageRows <= 0 {
		cfg.PageRows = 500
	}
	if cfg.OnBadRow == nil {
		cfg.OnBadRow = func() {}
	}
	x := &Conversations{c: c, cfg: cfg, apps: map[string]*client.Appender{}}
	x.seq.Store(time.Now().UnixMilli())
	return x
}

// Resolve implements core.Conversations. A conversation is found by its
// display name (an exact match of the name search) and counts when a
// ticket for both verbs, read and write, is granted. A directory that
// mints no tickets (an open development rig) cannot say, so the check
// passes there.
func (x *Conversations) Resolve(ctx context.Context, name string) (string, error) {
	found, err := findExact(ctx, x.c, name)
	if err != nil {
		return "", fmt.Errorf("find conversation %q: %w", name, refused(err))
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%w: the tenant has no conversation named %q", core.ErrNotFound, name)
	}

	if len(found) > 1 {
		return "", fmt.Errorf("%w: %d conversations are named %q; the bridge will not guess which one is public", core.ErrNotFound, len(found), name)
	}

	id := found[0].Namespace
	for _, verb := range []string{"read", "write"} {
		if err := x.mayDo(ctx, id, verb); err != nil {
			return "", err
		}
	}
	return id, nil
}

// ResolveID implements core.Conversations. The name search is the same
// as Resolve's; the conversation counts when id is among the conversations
// of that exact name, and a ticket for both verbs is granted. When id is
// not among them, a ticket for read tells the rest apart: the directory
// answers "namespace not pinned" for an id that is not in this tenant
// (ErrNotFound), refuses an id the identity may not read (ErrNoAccess),
// and grants an id of another name (ErrConversationMismatch).
func (x *Conversations) ResolveID(ctx context.Context, name, id string) (string, error) {
	found, err := findExact(ctx, x.c, name)
	if err != nil {
		return "", fmt.Errorf("find conversation %q: %w", name, refused(err))
	}
	named := false
	for _, f := range found {
		named = named || f.Namespace == id
	}
	if !named {
		if err := x.mayDo(ctx, id, "read"); err != nil {
			return "", err
		}
		return "", fmt.Errorf("%w: the conversation %s is not named %q", core.ErrConversationMismatch, id, name)
	}
	for _, verb := range []string{"read", "write"} {
		if err := x.mayDo(ctx, id, verb); err != nil {
			return "", err
		}
	}
	return id, nil
}

// mayDo asks the directory for a ticket of one verb. The directory
// answers 404 for two different things, told apart only by the body:
// "ticket minting not enabled" (an open development rig: it cannot say,
// so the check passes) and "namespace not pinned" (the namespace is not
// there for this tenant: ErrNotFound). Any other 404 is an error. 401,
// 403 and 423 mean no grant.
func (x *Conversations) mayDo(ctx context.Context, id, verb string) error {
	token, err := x.c.ActingToken(ctx)
	if err != nil {
		return fmt.Errorf("sign in: %w", refused(err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		x.c.Directory+"/auth/ticket?ns="+url.QueryEscape(id)+"&verbs="+verb, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := x.c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("ticket for %s: %w", verb, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return notFoundTicket(verb, body)
	case http.StatusForbidden:
		return ticketRefusal(verb, body)
	case http.StatusUnauthorized, http.StatusLocked:
		return fmt.Errorf("%w: %s: HTTP %d", core.ErrNoAccess, verb, resp.StatusCode)
	}
	return fmt.Errorf("ticket for %s: HTTP %d", verb, resp.StatusCode)
}

// refused maps an answer of 401, 403 or 423 (a revoked key, a refused
// token exchange, no grant) to core.ErrNoAccess, so the link check
// refuses the link and the runner stops it (SPEC §4.1). Any other error
// is kept as it is.
//
// A refusal of the bridge's sponsored seat (Refusal) is not no access: the
// organization is paused or disconnected, not its link refused.
func refused(err error) error {
	if mapped := Refusal(err); isSponsor(mapped) {
		return mapped
	}
	if !client.IsRefused(err) {
		return err
	}
	return fmt.Errorf("%w: %v", core.ErrNoAccess, err)
}

// memberURL answers the member to read from.
func (x *Conversations) memberURL(ctx context.Context, c *client.Client, id string) (string, error) {
	t, err := c.Route(ctx, id)
	switch {
	case err == nil:
		return t.ReadURL(), nil
	case client.IsNotFound(err):
		return "", fmt.Errorf("%w: route %s: %v", core.ErrNotFound, id, err)
	case isSponsor(Refusal(err)):
		return "", fmt.Errorf("route %s: %w", id, Refusal(err))
	case client.IsRefused(err):
		return "", fmt.Errorf("%w: route %s: %v", core.ErrNoAccess, id, err)
	}
	return "", fmt.Errorf("route %s: %w", id, err)
}

// Head implements core.Conversations.
func (x *Conversations) Head(ctx context.Context, id string) (int64, error) {
	member, err := x.memberURL(ctx, x.c, id)
	if err != nil {
		return 0, err
	}
	n, err := x.c.Head(ctx, member, id)
	if err != nil {
		return 0, fmt.Errorf("head %s: %w", id, err)
	}
	return n, nil
}

// errEnough ends a scan that has what it wants.
var errEnough = errors.New("enough rows")

// Scan implements core.Conversations. A row that does not decode is
// skipped and counted.
func (x *Conversations) Scan(ctx context.Context, id string, from int64, max int) ([]core.Post, error) {
	if max <= 0 {
		return nil, nil
	}
	member, err := x.memberURL(ctx, x.c, id)
	if err != nil {
		return nil, err
	}

	var out []core.Post
	opts := client.ScanOptions{Start: from, Page: int64(min(max, x.cfg.PageRows))}
	_, err = x.c.Scan(ctx, member, id, opts, func(offset int64, recs []types.Record) error {
		for i, rec := range recs {
			p, err := decodePost(rec)
			if err != nil {
				x.cfg.OnBadRow()
				continue
			}
			p.Position = offset + int64(i)
			out = append(out, p)
			if len(out) == max {
				return errEnough
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, fmt.Errorf("scan %s from %d: %w", id, from, err)
	}
	return out, nil
}

// Append implements core.Conversations. It refuses, with core.ErrBadPost,
// a post that breaks S4 (core.CheckBridgePost).
func (x *Conversations) Append(ctx context.Context, id string, posts []core.Post) (int64, error) {
	if len(posts) == 0 {
		return 0, nil
	}
	// S4 again, at the edge: a bug in the core cannot post an addressed
	// row as the bridge. One bad post refuses the whole batch.
	for _, p := range posts {
		if err := core.CheckBridgePost(p); err != nil {
			return 0, err
		}
	}
	recs := make([]types.Record, len(posts))
	for i, p := range posts {
		recs[i] = encodePost(p, x.seq.Add(1))
	}

	app, err := x.appender(ctx, id)
	if err != nil {
		return 0, err
	}
	res, err := app.Append(ctx, recs)
	if errors.Is(err, client.ErrDurabilityNotConfirmed) {
		return res.RowStart, nil // stored on the leader; the replicas are catching up
	}
	if err != nil {
		x.dropAppender(id, app)
		return 0, fmt.Errorf("append to %s: %w", id, kindRefusal(err))
	}
	return res.RowStart, nil
}

func (x *Conversations) appender(ctx context.Context, id string) (*client.Appender, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if a, ok := x.apps[id]; ok {
		return a, nil
	}
	var opts []client.AppenderOption
	if x.cfg.Sync {
		opts = append(opts, client.WithSync())
	}
	a, err := x.c.Appender(ctx, id, opts...)
	if err != nil {
		return nil, fmt.Errorf("open %s for writing: %w", id, err)
	}
	x.apps[id] = a
	return a, nil
}

func (x *Conversations) dropAppender(id string, a *client.Appender) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.apps[id] == a {
		delete(x.apps, id)
	}
}

// Wait implements core.Conversations. With a live tail it returns when a
// row at or after from is delivered. Without one, because there is no
// Tail client, the member does not serve it, or the tail failed, it
// sleeps the poll interval (at most d): the caller scans next either way.
func (x *Conversations) Wait(ctx context.Context, id string, from int64, d time.Duration) error {
	if x.tail(ctx, id, from, d) {
		return ctx.Err()
	}
	return sleep(ctx, min(d, x.cfg.PollInterval))
}

// tail waits on the live tail. It answers false when it could not.
func (x *Conversations) tail(ctx context.Context, id string, from int64, d time.Duration) bool {
	x.mu.Lock()
	off := x.noEvents
	x.mu.Unlock()
	if x.cfg.Tail == nil || off {
		return false
	}

	member, err := x.memberURL(ctx, x.cfg.Tail, id)
	if err != nil {
		return false
	}

	tctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	_, err = x.cfg.Tail.Events(tctx, member, id, client.EventsOptions{From: from}, func(offset int64, recs []types.Record) error {
		if offset+int64(len(recs)) > from {
			return errEnough
		}
		return nil
	})
	switch {
	case err == nil, errors.Is(err, errEnough), tctx.Err() != nil:
		return true
	case errors.Is(err, client.ErrEventsUnsupported):
		x.mu.Lock()
		x.noEvents = true
		x.mu.Unlock()
	}
	return false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// notFoundTicket reads a 404 from /auth/ticket (statefs
// cluster/pkg/api/identity.go writes {"error": "<message>"}).
func notFoundTicket(verb string, body []byte) error {
	msg := strings.TrimSpace(string(body))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	switch msg {
	case "ticket minting not enabled":
		return nil
	case "namespace not pinned":
		return fmt.Errorf("%w: %s: the namespace is not pinned in this tenant", core.ErrNotFound, verb)
	}
	return fmt.Errorf("ticket for %s: HTTP 404: %.200s", verb, msg)
}
