package lnclient

import "time"

// EventNodePaysSnapshot is published by the Greenlight backend with the
// node's full outgoing payment list. The transaction service uses it to fail
// pending outgoing rows left behind by a crash or restart that the node has
// no record of. Other backends never publish it.
const EventNodePaysSnapshot = "nwc_greenlight_node_pays_snapshot"

// NodePaysSnapshot lists every outgoing payment record on the node.
// ListStartedAt is when the listing was requested: a hub row created after
// that moment may not be visible in it yet.
type NodePaysSnapshot struct {
	ListStartedAt time.Time
	Pays          []NodePayRecord
}

// NodePayRecord is one node-side payment attempt.
type NodePayRecord struct {
	PaymentHash string
	Label       string
	Status      string // "complete", "pending" or "failed"
	CreatedAt   time.Time
	CompletedAt *time.Time
}
