// Package controller aggregates the macro components the API server talks to, so its constructor is handed one controller object
// instead of one argument per component.
package controller

import (
	"github.com/kakwa/strangsible/controller/playbook"
	"github.com/kakwa/strangsible/controller/projects"
	"github.com/kakwa/strangsible/controller/queue"
	"github.com/kakwa/strangsible/model"
)

// Controller holds the controller-layer components the API server depends on. Every field may be nil when its feature is not in
// use: Enqueuer when run triggering is unavailable, Syncer when a project has no git upstream.
type Controller struct {
	Applier  *playbook.Applier
	Store    *store.DB
	Enqueuer queue.RunEnqueuer
	Syncer   projects.Syncer
}
