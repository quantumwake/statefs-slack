package statefs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/types"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// JournalConfig configures Journal.
type JournalConfig struct {
	// Name is the display name of the journal namespace, for example
	// statefs-slack/T0123/journal (SPEC §4.4).
	Name string
	// Sync asks for sync durability on each append.
	Sync bool
	// Owner is the bridge's own membership id (the "membership" claim of
	// its token). The journal is only a namespace that this membership
	// owns; one with the name that another owns is never used.
	Owner string
}

// ErrForeignJournal: a namespace with the journal's name exists, and the
// bridge does not own it. The bridge refuses to start rather than adopt
// it: another writer's rows would be read as its pairs and cursors.
var ErrForeignJournal = errors.New("the journal's name is held by a namespace the bridge does not own")

// Journal implements core.Journal in one statefs namespace of its own. It
// finds the namespace by its display name and its owner, and makes it
// when it is not there: the bridge identity owns it.
type Journal struct {
	c   *client.Client
	cfg JournalConfig

	mu  sync.Mutex
	id  string
	app *client.Appender
}

// NewJournal builds a Journal on a statefs client.
func NewJournal(c *client.Client, cfg JournalConfig) *Journal {
	return &Journal{c: c, cfg: cfg}
}

// The journal's row fields (SPEC §4.4). thread is the post's thread root,
// which the in-memory pairs keep so a reply can name it.
const (
	jType, jConversation, jChannel = "type", "conversation", "channel"
	jConversationID                = "conversation_id"
	jEventID, jTS, jThreadTS       = "event_id", "ts", "thread_ts"
	jThread, jDir, jPosition       = "thread", "dir", "position"
	jSession                       = "session"
)

// encodeEntry writes every field that the entry holds, whatever its type:
// a restart must give back what the state was built from. A text that is
// empty is left out (a drop has no event id). The position of a pair is
// written always, as 0 is a true position, except NoPosition, which is
// the absence of one: a pair of v0.4.1 has none. v0.4.1 reads every field
// of every row, so it reads these rows too after a roll back.
func encodeEntry(e core.JournalEntry) types.Record {
	rec := types.Record{jType: e.Type, jConversation: e.Conversation, jChannel: e.Channel}
	for key, v := range map[string]string{
		jConversationID: e.ConversationID, jEventID: e.EventID, jTS: e.TS, jThreadTS: e.ThreadTS,
		jThread: e.Thread, jDir: e.Dir, jSession: e.Session,
	} {
		if v != "" {
			rec[key] = v
		}
	}
	switch {
	case e.Type == core.EntryPair && e.Position != core.NoPosition, e.Type != core.EntryPair && e.Position != 0, e.Type == core.EntryOut:
		rec[jPosition] = e.Position
	}
	return rec
}

// decodeEntry reads a row. A pair with no position (v0.4.1 wrote none)
// has NoPosition, never 0.
func decodeEntry(rec types.Record) (core.JournalEntry, bool) {
	e := core.JournalEntry{
		Type: str(rec[jType]), Conversation: str(rec[jConversation]), ConversationID: str(rec[jConversationID]), Channel: str(rec[jChannel]),
		EventID: str(rec[jEventID]), TS: str(rec[jTS]), ThreadTS: str(rec[jThreadTS]),
		Thread: str(rec[jThread]), Dir: str(rec[jDir]), Session: str(rec[jSession]), Position: integer(rec[jPosition]),
	}
	if _, ok := integerOK(rec[jPosition]); !ok && e.Type == core.EntryPair {
		e.Position = core.NoPosition
	}
	return e, e.Type != ""
}

// ensure answers the id of the journal namespace.
func (j *Journal) ensure(ctx context.Context) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.id != "" {
		return j.id, nil
	}
	if j.cfg.Owner == "" {
		return "", fmt.Errorf("journal %s: the bridge's membership is not known, so its journal cannot be told from another's", j.cfg.Name)
	}

	id, err := j.find(ctx)
	if err != nil || id != "" {
		j.id = id
		return id, err
	}

	created, err := j.c.CreateNamespaceWith(ctx, client.CreateNamespaceOpts{
		DisplayName: j.cfg.Name,
		Scope:       map[string]any{"source": "statefs-slack", "feed": "journal"},
	})
	if err == nil {
		j.id = created.Namespace
		return j.id, nil
	}
	if !client.IsConflict(err) {
		return "", fmt.Errorf("create journal %s: %w", j.cfg.Name, err)
	}

	// The name was taken between the find and the create: take it only
	// when it is the bridge's own (a second start of the same bridge).
	id, err = j.find(ctx)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("create journal %s: the name is taken, but no namespace has it", j.cfg.Name)
	}
	j.id = id
	return id, nil
}

// find answers the id of the namespace named exactly Name that the
// bridge owns, or "" when there is none. When there are several, it
// takes the smallest id on every run. A namespace with the name that
// another owns is ErrForeignJournal.
func (j *Journal) find(ctx context.Context) (string, error) {
	found, err := findExact(ctx, j.c, j.cfg.Name)
	if err != nil {
		return "", fmt.Errorf("find journal %s: %w", j.cfg.Name, err)
	}
	var foreign []string
	for _, m := range found {
		if m.OwnerMembershipID == j.cfg.Owner {
			return m.Namespace, nil
		}
		foreign = append(foreign, fmt.Sprintf("%s (owner %q)", m.Namespace, m.OwnerMembershipID))
	}
	if len(foreign) > 0 {
		return "", fmt.Errorf("%w: %s is %s; the bridge's membership is %s. Remove or rename it, or name another journal",
			ErrForeignJournal, j.cfg.Name, strings.Join(foreign, ", "), j.cfg.Owner)
	}
	return "", nil
}

// namePage is how many rows one name search asks for.
const namePage = 100

// findExact answers every namespace whose display name is name, smallest
// id first. The directory's name search finds substrings, one page at a
// time, so it reads every page.
func findExact(ctx context.Context, c *client.Client, name string) ([]client.NamespaceMeta, error) {
	seen := map[string]bool{}
	var out []client.NamespaceMeta
	for offset := 0; ; offset += namePage {
		page, err := c.FindNamespacesByOwner(ctx, "", name, namePage, offset)
		if err != nil {
			return nil, err
		}
		fresh := 0
		for _, m := range page {
			if seen[m.Namespace] {
				continue
			}
			seen[m.Namespace] = true
			fresh++
			if m.DisplayName == name {
				out = append(out, m)
			}
		}
		// A short page is the last; a page with nothing new means the
		// directory ignores the offset, and asking on would never end.
		if len(page) < namePage || fresh == 0 {
			break
		}
	}
	slices.SortFunc(out, func(a, b client.NamespaceMeta) int { return strings.Compare(a.Namespace, b.Namespace) })
	return out, nil
}

// Load implements core.Journal: every row, in order, one at a time. The
// rows of a scan batch are decoded and given to each as they come; when
// each answers an error the scan stops.
func (j *Journal) Load(ctx context.Context, each func(core.JournalEntry) error) error {
	id, err := j.ensure(ctx)
	if err != nil {
		return err
	}
	target, err := j.c.Route(ctx, id)
	if err != nil {
		return fmt.Errorf("route journal: %w", err)
	}

	var stopped error
	_, err = j.c.Scan(ctx, target.ReadURL(), id, client.ScanOptions{}, func(_ int64, recs []types.Record) error {
		for _, rec := range recs {
			e, ok := decodeEntry(rec)
			if !ok {
				continue
			}
			if stopped = each(e); stopped != nil {
				return stopped
			}
		}
		return nil
	})
	if stopped != nil {
		return stopped
	}
	if err != nil {
		return fmt.Errorf("scan journal: %w", err)
	}
	return nil
}

// Record implements core.Journal.
func (j *Journal) Record(ctx context.Context, entries []core.JournalEntry) error {
	if len(entries) == 0 {
		return nil
	}
	recs := make([]types.Record, len(entries))
	for i, e := range entries {
		recs[i] = encodeEntry(e)
	}

	id, err := j.ensure(ctx)
	if err != nil {
		return err
	}
	app, err := j.appender(ctx, id)
	if err != nil {
		return err
	}
	_, err = app.Append(ctx, recs)
	if errors.Is(err, client.ErrDurabilityNotConfirmed) {
		return nil // stored on the leader; the replicas are catching up
	}
	if err != nil {
		j.dropAppender(app)
		return fmt.Errorf("append to journal: %w", err)
	}
	return nil
}

func (j *Journal) appender(ctx context.Context, id string) (*client.Appender, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.app != nil {
		return j.app, nil
	}
	var opts []client.AppenderOption
	if j.cfg.Sync {
		opts = append(opts, client.WithSync())
	}
	app, err := j.c.Appender(ctx, id, opts...)
	if err != nil {
		return nil, fmt.Errorf("open journal: %w", err)
	}
	j.app = app
	return app, nil
}

// dropAppender forgets a write session that failed, so the next append
// finds the leader again.
func (j *Journal) dropAppender(app *client.Appender) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.app == app {
		j.app = nil
	}
}
