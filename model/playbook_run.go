package store

// PlaybookLog is one message emitted for a run outside a host task: a play
// banner, warning or host-less error. Carried on Result and RPC, not persisted.
type PlaybookLog struct {
	// Event names the source of the message, e.g. play_start, warning, error.
	Event string `json:"event,omitempty"`
	// Message is the text Ansible emitted for this event.
	Message string `json:"message"`
}
