package project_manager

import (
	"context"

	"github.com/kakwa/strangsible/config"
)

// Syncer syncs a git-backed project. It is implemented by Manager and is the
// narrow view of the project manager the API layer uses: the hook endpoint
// syncs a checkout on request and refreshes the applier's view from the
// resolved project configs.
type Syncer interface {
	Sync(ctx context.Context, project, branch string) (string, bool, error)
	// Projects reports the resolved project configs, so the applier's view
	// can be refreshed after a hook.
	Projects() []cfg.ProjectConfig
}
