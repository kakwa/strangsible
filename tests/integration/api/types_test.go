package api_test

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
)

// Local mirrors of the server's JSON response shapes. The integration tests
// decode into these instead of depending on unexported server types.
type projectInfo struct {
	Name      string         `json:"name"`
	Playbooks []playbookInfo `json:"playbooks,omitempty"`
}

type playbookInfo struct {
	Name             string     `json:"name"`
	Playbook         string     `json:"playbook"`
	Inventory        string     `json:"inventory"`
	LastStatus       string     `json:"last_status,omitempty"`
	LastRunID        uuid.UUID  `json:"last_run_id,omitempty"`
	LastRunAt        *time.Time `json:"last_run_at,omitempty"`
	Hosts            int        `json:"hosts"`
	FailedHosts      int        `json:"failed_hosts"`
	UnreachableHosts int        `json:"unreachable_hosts"`
}

type meResponse struct {
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username,omitempty"`
	Role          string `json:"role,omitempty"`
}

// testLinks mirrors the shared `_links` object of every list response.
type testLinks struct {
	Limit   int               `json:"limit"`
	HasMore bool              `json:"has_more"`
	Self    string            `json:"self"`
	First   string            `json:"first"`
	Next    string            `json:"next"`
	Prev    string            `json:"prev"`
	NextQS  map[string]string `json:"next_qs"`
	PrevQS  map[string]string `json:"prev_qs"`
}

func decodeList[T any](t GinkgoTInterface, body []byte) ([]T, testLinks) {
	t.Helper()
	var envelope struct {
		Data  []T       `json:"data"`
		Links testLinks `json:"_links"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode list envelope: %v (body %s)", err, body)
	}
	if envelope.Data == nil {
		t.Fatalf("list data is null, want an array (body %s)", body)
	}
	return envelope.Data, envelope.Links
}
