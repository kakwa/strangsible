package project_manager

import (
	"context"

	"github.com/kakwa/strangsible/config"
)

// Syncer is the narrow project-manager view the API uses: the hook endpoint
// syncs a checkout on request and refreshes the applier's view from configs.
type Syncer interface {
	Sync(ctx context.Context, project, branch string) (string, bool, error)
	// Projects reports the resolved project configs, so the applier's view
	// can be refreshed after a hook.
	Projects() []cfg.ProjectConfig
}
