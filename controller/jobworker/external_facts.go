package jobworker

import (
	"context"

	"encoding/json"
	"fmt"
	"github.com/kakwa/strangsible/controller/jobprotocol"
	"os"
	"time"

	"github.com/kakwa/strangsible/model"
)

// factsVariable is the name under which a run's external facts are injected into the playbook as a dict keyed by host
// name; a playbook reads another host's facts as {{ external_fact.<host>.<fact> }}.
const factsVariable = "external_fact"

// ExternalFactsProvider lists stored hosts and their facts so the worker can inject another host's facts into a run;
// it is resolved at run time in the worker, so no fact material crosses the master/worker wire. store.Store satisfies it.
type ExternalFactsProvider interface {
	ListHosts(ctx context.Context) ([]store.HostRecord, error)
}

// injectExternalFacts collects the stored facts of every host of the run's project, writes them to a private file and
// returns args extended with the extra-vars argument pointing at it, plus a cleanup; projects with no facts add nothing.
func (s *Server) injectExternalFacts(req jobprotocol.RunArgs, args []string) ([]string, func(), error) {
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

	// Build the external_fact dict in a private 0600 file; it holds the
	// project's host facts only for the run, and cleanup removes it when the run ends.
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
