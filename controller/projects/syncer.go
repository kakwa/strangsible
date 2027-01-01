package projects

import (
	"context"
	"time"

	"github.com/kakwa/strangsible/config"
)

// Syncer is the narrow project-manager view the API uses: the hook endpoint
// syncs a checkout on request and refreshes the applier's view from configs.
type Syncer interface {
	Sync(ctx context.Context, project, branch string) (string, bool, error)
	// Projects reports the resolved project configs, so the applier's view
	// can be refreshed after a hook.
	Projects() []cfg.ProjectConfig
	// LastSync reports when a project's checkout was last synced; ok is false
	// when the project is not git-backed or has never synced.
	LastSync(project string) (time.Time, bool)
}
