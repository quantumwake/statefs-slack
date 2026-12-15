package core

// Observation names what the use cases tell the app, for its metrics and
// logs. The use cases count nothing themselves.
type Observation struct {
	Link Link
	What string
}

// What the use cases observe.
const (
	ObsSent        = "out_sent"       // a post went to Slack
	ObsSkipped     = "out_skipped"    // a row stayed out of Slack
	ObsSecret      = "out_secret"     // a post that looks like a secret stayed out of Slack
	ObsRejected    = "out_rejected"   // Slack refused a message twice; it is dropped
	ObsRateLimited = "out_rate_limit" // Slack answered 429 and the message waited
	ObsCarried     = "in_carried"     // a Slack message became a post
	ObsIgnored     = "in_ignored"     // a bot message, a subtype, a repeat
	ObsDropped     = "in_dropped"     // a user over the per-minute limit
	ObsQueueFull   = "in_queue_full"  // the in queue was full; catch-up reads the rest
	ObsCatchUp     = "in_catch_up"    // one catch-up pass ended
	// ObsInRateLimited: Slack answered 429 to a history or replies read,
	// and catch-up waited.
	ObsInRateLimited = "in_rate_limit"
	ObsWithdrawn     = "in_withdrawn" // a deleted Slack message was withdrawn in the conversation
	ObsOutOfLink     = "in_unlinked"  // an event for a channel with no running link
	ObsAddressed     = "in_addressed" // a Slack message was addressed to one agent (SPEC-0005)
	ObsDecided       = "in_decided"   // a click answered a question of an agent (SPEC-0006)
)

// Observer receives observations. A nil Observer is no observer.
type Observer func(Observation)

func (o Observer) tell(l Link, what string) {
	if o != nil {
		o(Observation{Link: l, What: what})
	}
}
