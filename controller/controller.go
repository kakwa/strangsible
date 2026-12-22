// Package controller aggregates the macro components the API server talks to, so its constructor is handed one controller object
// instead of one argument per component.
package controller

import (
	"github.com/kakwa/strangsible/controller/ansible_playbook_wrapper"
	"github.com/kakwa/strangsible/controller/jobqueue"
	"github.com/kakwa/strangsible/controller/project_manager"
	"github.com/kakwa/strangsible/model"
)

// Controller holds the controller-layer components the API server depends on. Every field may be nil when its feature is not in
// use: Enqueuer when run triggering is unavailable, Syncer when a project has no git upstream.
type Controller struct {
	Applier  *ansible_playbook_wrapper.Ansible
	Store    store.Store
	Enqueuer jobqueue.RunEnqueuer
	Syncer   project_manager.Syncer
}
