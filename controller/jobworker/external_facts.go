package jobworker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/kakwa/strangsible/model"
)

// factsVariable is the name under which a run's external facts are injected
// into the playbook, as a single dict keyed by host name. A playbook reads
// another host's facts as {{ external_fact.<host>.<fact> }}.
const factsVariable = "external_fact"

// ExternalFactsProvider lists the stored hosts and their facts so the worker
// can inject another host's facts into a run. Like SecretProvider it is
// resolved at run time in the worker, so no fact material crosses the
// master/worker wire. store.Store satisfies it.
type ExternalFactsProvider interface {
	ListHosts(ctx context.Context) ([]store.HostRecord, error)
}

// injectExternalFacts collects the stored facts of every host of the run's
// project, writes them to a private file and returns the args extended with
// the extra-vars argument that points Ansible at it, plus a cleanup that
// removes the file. Hosts without stored facts are omitted, and a project
// with no facts at all adds nothing: the playbook then simply sees no
// external_fact variable.
func (s *Server) injectExternalFacts(req RunArgs, args []string) ([]string, func(), error) {
	cleanup := func() {}
	if s.facts == nil {
		return nil, cleanup, fmt.Errorf("external facts are requested but the worker has no store to resolve them")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hosts, err := s.facts.ListHosts(ctx)
	if err != nil {
		return nil, cleanup, fmt.Errorf("list hosts for external facts: %w", err)
	}

	facts := map[string]any{}
	for _, h := range hosts {
		if h.Project != req.Project || len(h.Facts) == 0 || string(h.Facts) == "null" {
			continue
		}
		var v any
		if err := json.Unmarshal(h.Facts, &v); err != nil {
			continue
		}
		facts[h.Name] = v
	}
	if len(facts) == 0 {
		return args, cleanup, nil
	}

	// Build the external_fact dict and write it to a private file (0600).
	// The file holds the project's host facts for the duration of the run
	// only; cleanup removes it when the run ends.
	payload, err := json.Marshal(map[string]any{factsVariable: facts})
	if err != nil {
		return nil, cleanup, fmt.Errorf("encode external facts: %w", err)
	}
	f, err := os.CreateTemp(s.scratch, factsVariable+"-*.json")
	if err != nil {
		return nil, cleanup, fmt.Errorf("create external facts file: %w", err)
	}
	if _, werr := f.Write(payload); werr != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, cleanup, fmt.Errorf("write external facts file: %w", werr)
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(f.Name())
		return nil, cleanup, fmt.Errorf("close external facts file: %w", cerr)
	}
	cleanup = func() { _ = os.Remove(f.Name()) }

	injected := append(append([]string{}, args...), "--extra-vars", "@"+f.Name())
	return injected, cleanup, nil
}
