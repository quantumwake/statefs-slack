package app

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/quantumwake/statefs-slack/internal/core"
)

// Metrics counts what the bridge does, in the Prometheus text format
// (SPEC §4.8). It writes the format itself, because app imports core and
// the standard library only. Every name starts with statefs_slack_.
type Metrics struct {
	mu       sync.Mutex
	counters map[series]float64
	gauges   map[series]float64
}

// series is one metric name with one label value.
type series struct{ name, label, value string }

// NewMetrics makes an empty Metrics.
func NewMetrics() *Metrics {
	return &Metrics{counters: map[series]float64{}, gauges: map[series]float64{}}
}

// helps is the help text of each metric.
var helps = map[string]string{
	"statefs_slack_out_sent_total":         "Posts sent to Slack, by conversation.",
	"statefs_slack_out_skipped_total":      "Rows that stayed out of Slack (not a post, no-slack, own row), by conversation.",
	"statefs_slack_out_secret_total":       "Posts kept out of Slack because their text looks like a secret, by conversation.",
	"statefs_slack_in_withdrawn_total":     "Deleted Slack messages withdrawn in the conversation, by conversation.",
	"statefs_slack_out_rejected_total":     "Messages Slack refused for good, twice; they are dropped, by conversation.",
	"statefs_slack_out_rate_limited_total": "Slack 429 answers that made a message wait, by conversation.",
	"statefs_slack_in_carried_total":       "Slack messages that became posts, by conversation.",
	"statefs_slack_in_ignored_total":       "Slack messages skipped: a bot, a subtype, a repeat, by conversation.",
	"statefs_slack_in_dropped_total":       "Slack messages dropped by the per-user rate limit, by conversation.",
	"statefs_slack_in_queue_full_total":    "Events refused by a full in queue (catch-up reads them), by conversation.",
	"statefs_slack_in_catch_up_total":      "Catch-up passes done, by conversation.",
	"statefs_slack_in_rate_limited_total":  "Slack 429 answers to a catch-up read; catch-up waited and asked again, by conversation.",
	"statefs_slack_in_unlinked_total":      "Events for a channel with no running link.",
	"statefs_slack_links_refused_total":    "Link checks that refused a link, by reason.",
	"statefs_slack_bad_rows_total":         "Conversation rows that did not decode as a post.",
	"statefs_slack_links_running":          "Links that run now.",
	"statefs_slack_socket_connected":       "1 while the Socket Mode connection is up.",
}

// obsMetric maps what the use cases observe to a metric name.
var obsMetric = map[string]string{
	core.ObsSent: "statefs_slack_out_sent_total", core.ObsSkipped: "statefs_slack_out_skipped_total",
	core.ObsRejected: "statefs_slack_out_rejected_total", core.ObsSecret: "statefs_slack_out_secret_total", core.ObsWithdrawn: "statefs_slack_in_withdrawn_total", core.ObsRateLimited: "statefs_slack_out_rate_limited_total",
	core.ObsCarried: "statefs_slack_in_carried_total", core.ObsIgnored: "statefs_slack_in_ignored_total",
	core.ObsDropped: "statefs_slack_in_dropped_total", core.ObsQueueFull: "statefs_slack_in_queue_full_total",
	core.ObsCatchUp: "statefs_slack_in_catch_up_total", core.ObsOutOfLink: "statefs_slack_in_unlinked_total",
	core.ObsInRateLimited: "statefs_slack_in_rate_limited_total",
}

// Observe counts one observation of the use cases. It is a core.Observer.
func (m *Metrics) Observe(o core.Observation) {
	name, ok := obsMetric[o.What]
	if !ok {
		return
	}
	label := o.Link.Conversation
	if o.What == core.ObsOutOfLink {
		label = ""
	}
	m.add(name, label)
}

func (m *Metrics) add(name, conversation string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := series{name: name}
	if conversation != "" {
		s.label, s.value = "conversation", conversation
	}
	m.counters[s]++
}

// Refused counts a link that a check refused, by reason.
func (m *Metrics) Refused(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counters[series{"statefs_slack_links_refused_total", "reason", reason}]++
}

// BadRow counts a conversation row that did not decode.
func (m *Metrics) BadRow() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counters[series{name: "statefs_slack_bad_rows_total"}]++
}

func (m *Metrics) setGauge(name string, v float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauges[series{name: name}] = v
}

// Write writes every metric in the Prometheus text format, sorted.
func (m *Metrics) Write(w io.Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	byName := map[string][]string{}
	add := func(all map[series]float64) {
		for s, v := range all {
			line := s.name
			if s.label != "" {
				line += fmt.Sprintf("{%s=%q}", s.label, s.value)
			}
			byName[s.name] = append(byName[s.name], fmt.Sprintf("%s %g", line, v))
		}
	}
	add(m.counters)
	add(m.gauges)

	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		kind := "counter"
		if !strings.HasSuffix(n, "_total") {
			kind = "gauge"
		}
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", n, helps[n], n, kind)
		sort.Strings(byName[n])
		for _, l := range byName[n] {
			fmt.Fprintln(w, l)
		}
	}
}

// Handler serves /metrics.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		m.Write(w)
	})
}
